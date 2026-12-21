import { defineConfig, type Plugin, type PluginOption } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { readFileSync } from 'node:fs'
import http from 'node:http'
import { fileURLToPath, URL } from 'node:url'

/**
 * 版本號的唯一來源是 `src-tauri/tauri.conf.json`（App 殼層與安裝檔都讀它）。
 * 前端在建置時把同一個值注入成常數，設定頁才不會出現「兩邊版本不一致」。
 */
function readAppVersion(): { version: string; build: string } {
  try {
    const path = fileURLToPath(new URL('../../../src-tauri/tauri.conf.json', import.meta.url))
    const conf = JSON.parse(readFileSync(path, 'utf8')) as {
      version?: string
      bundle?: { android?: { versionCode?: number } }
    }
    return {
      version: conf.version ?? '0.0.0',
      build: conf.bundle?.android?.versionCode ? String(conf.bundle.android.versionCode) : ''
    }
  } catch {
    // 純 web 部署不一定有 src-tauri/：退回 0.0.0，不要讓建置直接失敗。
    return { version: '0.0.0', build: '' }
  }
}

const appVersion = readAppVersion()

/**
 * dev hub（`scripts/dev-hub.ps1`）：一台 Vite 同時餵 web、Windows 桌面、WSL 的
 * Linux 桌面與 Android，前端只編一次、HMR 廣播給所有客戶端。
 *
 * WSL2 是 NAT，Linux 的 WebView 只能經 gateway IP 連回 Windows；Android 走
 * `adb reverse`。兩者都要 Vite 綁 0.0.0.0，因此用環境變數開關，預設仍只綁
 * loopback（避免不小心把/dev server 與 /api proxy 開到整個網段）。
 */
const devHost = process.env.WEBNOTE_VITE_HOST?.trim() || '127.0.0.1'
const devPort = Number(process.env.WEBNOTE_VITE_PORT ?? '') || 5173
/** 頁面 origin 的 /api 要打到哪台後端（dev hub 會起一台 standalone sidecar）。 */
const apiTarget = process.env.WEBNOTE_VITE_API_TARGET?.trim() || 'http://127.0.0.1:8080'

/**
 * 行動端 dev 的 HMR 補丁（只注入 dev）。
 *
 * 行動端 dev 時 Tauri 會把 dev server 代理到 `http://tauri.localhost`
 * （`PROXY_DEV_SERVER = cfg!(all(dev, mobile))`），頁面的 origin 因此不是
 * localhost。Vite 的 HMR 客戶端照 `location` 去連 `ws://tauri.localhost`，
 * 而那條自訂協定沒有 WebSocket → 存檔只會有「連線失敗」，畫面永遠不會更新
 * （只能手動整頁重載）。
 *
 * 這裡在頁面最前面（早於 Vite 注入的 /@vite/client）補一段 shim：把指向
 * `tauri.localhost` 的 WebSocket 改寫到 `localhost:<devPort>`——那是
 * `adb reverse tcp:5173 tcp:5173` 出去的 Windows Vite，原本就在通。
 *
 * 不改 `server.hmr.host` 的原因：那份設定是「所有客戶端共用」的，硬寫
 * localhost 會讓 WSL 的 Linux 桌面（經 gateway IP 連進來）反而連不到。
 */
function mobileDevHmrShim(port: number): Plugin {
  return {
    name: 'webnote-mobile-dev-hmr-shim',
    apply: 'serve',
    transformIndexHtml(html) {
      const shim = [
        '<script>(function(){',
        `var p=${port};`,
        "if(location.hostname!=='tauri.localhost')return;",
        'var N=window.WebSocket;',
        'function W(u,pr){try{var x=new URL(u,"http://localhost");',
        'if(x.hostname==="tauri.localhost"){x.hostname="localhost";x.port=String(p);u=x.toString()}}catch(e){}',
        'return pr===undefined?new N(u):new N(u,pr)}',
        'W.prototype=N.prototype;W.CONNECTING=0;W.OPEN=1;W.CLOSING=2;W.CLOSED=3;',
        'window.WebSocket=W})()</script>'
      ].join('')
      return html.replace('</head>', `${shim}</head>`)
    }
  }
}

/**
 * Windows 上「讀取剛變動的檔案」會偶發 `EBUSY: resource busy or locked`：
 * 編輯器存檔、防毒即時掃描、`git checkout` 一次重寫多個檔案時，檔案會有一小段
 * 時間被獨佔。Vite 的 HMR 讀檔（`readModifiedFile`，由 `@vitejs/plugin-vue`
 * 的 `handleHotUpdate` 呼叫）沒有重試，於是整個畫面跳出紅色錯誤層，得手動
 * 關掉或等下一次成功的更新。
 *
 * 這裡把每個外掛的 HMR 讀檔包一層「遇到鎖住就重試」：通常 20–200ms 內就解得開，
 * 使用者只會看到一次正常的熱更新。只影響 dev server 的 HMR 路徑，不動正式版。
 */
const FILE_LOCKED = new Set(['EBUSY', 'EPERM', 'EACCES'])

async function readWithRetry(read: () => Promise<string>, budgetMs = 2000): Promise<string> {
  const start = Date.now()
  for (;;) {
    try {
      return await read()
    } catch (err) {
      // 鎖住的時間通常只有幾十毫秒（存檔／防毒掃描），2 秒是很寬的餘裕；
      // 真的超過就照原樣拋出，讓錯誤層顯示「有東西一直佔著檔案」而不是靜靜失敗。
      if (Date.now() - start > budgetMs || !FILE_LOCKED.has((err as NodeJS.ErrnoException)?.code ?? '')) {
        throw err
      }
      await new Promise((resolve) => setTimeout(resolve, 25))
    }
  }
}

/** 包住單一外掛的 `handleHotUpdate`／`hotUpdate`，替 `ctx.read()` 加重試。 */
function retryHotUpdateRead(plugin: PluginOption): PluginOption {
  // 很多外掛（例如 `tailwindcss()`）回傳的是「外掛陣列」。**不要**用 `{...plugin}` 複製：
  // 展開陣列只會得到 `{0:…,1:…}` 這種沒有 name 的假外掛，Vite 會直接忽略它——
  // 症狀是整站樣式消失（Tailwind 沒掛上），而四個殼層共用同一台 Vite，於是全部一起壞。
  // 因此一律「就地」換掉鉤子，保留外掛物件本身（含 getter／原型／未列舉屬性）。
  if (Array.isArray(plugin)) return plugin.map(retryHotUpdateRead)
  if (!plugin || typeof plugin !== 'object') return plugin
  const target = plugin as Plugin & { handleHotUpdate?: unknown; hotUpdate?: unknown }
  for (const key of ['handleHotUpdate', 'hotUpdate'] as const) {
    const hook = target[key]
    if (!hook) continue
    const isObject = typeof hook === 'object' && hook !== null && 'handler' in hook
    const fn = (isObject ? (hook as { handler: unknown }).handler : hook) as
      | ((ctx: { read: () => Promise<string> }) => unknown)
      | undefined
    if (typeof fn !== 'function') continue
    const wrapped = (ctx: { read: () => Promise<string> }) =>
      fn({ ...ctx, read: () => readWithRetry(ctx.read) })
    target[key] = isObject ? { ...(hook as object), handler: wrapped } : wrapped
  }
  return plugin
}

export default defineConfig({
  plugins: [vue(), tailwindcss()].map(retryHotUpdateRead).concat(mobileDevHmrShim(devPort)),
  define: {
    __APP_VERSION__: JSON.stringify(appVersion.version),
    __APP_BUILD__: JSON.stringify(appVersion.build),
    __APP_BUILT_AT__: JSON.stringify(new Date().toISOString())
  },
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url))
    }
  },
  server: {
    // Tauri 的 WebView2 以 127.0.0.1 連 localhost；預設只綁 [::1] 會連不到。
    host: devHost,
    port: devPort,
    // 埠被占用時直接失敗，避免 Tauri 載到錯誤的伺服器。
    strictPort: true,
    watch: {
      // 檔案還在被寫入就先不要發 change 事件（Windows 的防毒掃描／編輯器存檔
      // 會在這段時間獨佔檔案，HMR 讀檔就會 EBUSY）。
      awaitWriteFinish: { stabilityThreshold: 150, pollInterval: 50 }
    },
    proxy: {
      '/api': {
        target: apiTarget,
        changeOrigin: true,
        // http-proxy 沒給 agent 時會對後端送 `Connection: close`，Go 回的 close 再被轉給瀏覽器，
        // 變成每個請求都開新的 TCP 連線。連續分段上傳（匯入 .nsx）幾十段後就會撞上 Windows
        // loopback 的 TIME_WAIT，某段卡 21 秒連線逾時後失敗。不要拿掉。
        agent: new http.Agent({ keepAlive: true })
      }
    }
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 1600
  }
})
