import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { VueQueryPlugin } from '@tanstack/vue-query'
import App from './App.vue'
import { router } from './router'
import { configureApiAuth } from './api/client'
import { useSessionStore } from './stores/session'
import { ApiBaseUnavailableError, ensureApiReady, isIosApp, isNative } from './platform'
import { installNativeActions } from './native-actions'
import { installI18n, t } from './i18n'
// RTL（ar）UI 字：打包進 App，避開 CSP 擋外連字型 CDN。
import '@fontsource/noto-sans-arabic/arabic-400.css'
import '@fontsource/noto-sans-arabic/arabic-500.css'
import '@fontsource/noto-sans-arabic/arabic-600.css'
import '@fontsource/noto-sans-arabic/arabic-700.css'
import './styles/main.css'

/** 等待 sidecar 就緒時的過場畫面（只在 native 模式出現）。 */
function renderBootNotice(text: string, detail?: string): HTMLElement | null {
  const mountEl = document.getElementById('app')
  if (!mountEl) return null
  const box = document.createElement('div')
  box.setAttribute('role', 'status')
  box.style.cssText =
    'min-height:100vh;display:flex;flex-direction:column;gap:12px;align-items:center;' +
    'justify-content:center;padding:24px;text-align:center;' +
    'font-family:system-ui,-apple-system,"Segoe UI",sans-serif;color:#334155;'
  const title = document.createElement('p')
  title.textContent = text
  title.style.cssText = 'margin:0;font-size:15px;font-weight:600;'
  box.appendChild(title)
  if (detail) {
    const sub = document.createElement('p')
    sub.textContent = detail
    sub.style.cssText =
      'margin:0;font-size:13px;color:#64748b;max-width:42em;line-height:1.6;white-space:pre-line'
    box.appendChild(sub)
  }
  mountEl.replaceChildren(box)
  return box
}

function renderBootError(err: unknown): void {
  const detail =
    err instanceof ApiBaseUnavailableError
      ? err.message
      : err instanceof Error
        ? err.message
        : t('boot.unknownError')
  const logPath = window.__WEBNOTE_SIDECAR_LOG__
  const box = renderBootNotice(
    t('boot.failedTitle'),
    logPath ? t('boot.logPath', { detail, path: logPath }) : detail
  )
  if (!box) return

  const restart = window.__WEBNOTE_RESTART_SIDECAR__
  const retry = document.createElement('button')
  retry.type = 'button'
  retry.textContent = restart ? t('boot.restartService') : t('common.retry')
  retry.style.cssText =
    'margin-top:4px;padding:8px 20px;border-radius:8px;border:1px solid #cbd5e1;' +
    'background:#fff;cursor:pointer;font-size:14px;'
  retry.addEventListener('click', () => {
    if (!restart) {
      window.location.reload()
      return
    }
    retry.disabled = true
    retry.textContent = t('boot.restarting')
    restart()
      .then(() => window.location.reload())
      .catch(() => {
        retry.disabled = false
        retry.textContent = t('boot.restartFailed')
      })
  })
  box.appendChild(retry)
}

/**
 * 殼層若在「建窗當下」就啟動失敗，會注入 `__WEBNOTE_BOOT_ERROR__`。
 * 但使用者按過「重新啟動服務」後會 reload，此時 sidecar 可能已經正常——先問殼層要最新位址，
 * 拿得到就繼續正常啟動，避免永遠卡在錯誤頁。
 */
async function resolveBootError(): Promise<boolean> {
  const message = window.__WEBNOTE_BOOT_ERROR__
  if (!message) return false
  const invoke = window.__WEBNOTE_INVOKE__
  if (invoke) {
    const base = await invoke('api_base').catch(() => null)
    if (typeof base === 'string' && base.trim()) {
      window.__WEBNOTE_API_BASE__ = base.trim()
      return false
    }
  }
  renderBootError(new Error(message))
  return true
}

/** iOS 殼層：鎖住網頁式縮放，並套用較大的閱讀字級。 */
function applyIosChrome(): void {
  if (typeof window === 'undefined') return
  if (!(window.__WEBNOTE_IOS__ === true || isIosApp())) return
  document.documentElement.classList.add('platform-ios')
  const meta = document.querySelector('meta[name="viewport"]')
  meta?.setAttribute(
    'content',
    'width=device-width, initial-scale=1, minimum-scale=1, maximum-scale=1, user-scalable=no, viewport-fit=cover'
  )
}

async function bootstrap(): Promise<void> {
  // 語系要在 mount 前就決定：第一幀就該是正確語言，避免閃一下英文再變中文。
  // installI18n() 只負責同步 <html lang>，實際翻譯由元件渲染時呼叫 t() 取得。
  installI18n()
  applyIosChrome()

  if (await resolveBootError()) return
  // 桌面版：外部連結／附件下載改走系統整合（web 模式直接跳過）。
  installNativeActions()

  // web 模式沒有 sidecar，ensureApiReady() 會立刻回傳同源，不會有過場畫面。
  let notice: HTMLElement | null = null
  if (isNative()) {
    notice = renderBootNotice(t('boot.starting'), t('boot.startingDetail'))
  }

  try {
    await ensureApiReady()
  } catch (err) {
    renderBootError(err)
    return
  }
  // iOS 旗標可能在頁面載入完成後才注入，就緒後再套一次。
  applyIosChrome()

  notice?.remove()

  const app = createApp(App)
  const pinia = createPinia()

  app.use(pinia)
  app.use(VueQueryPlugin, {
    queryClientConfig: {
      defaultOptions: {
        queries: {
          staleTime: 15_000,
          refetchOnWindowFocus: false
        }
      }
    }
  })

  const session = useSessionStore()
  configureApiAuth({
    getAuthToken: () => session.token,
    getPrivateToken: () => (session.privateUnlocked ? session.privateToken : null),
    onUnauthorized: () => {
      session.handleUnauthorized()
      if (router.currentRoute.value.name !== 'login') {
        void router.replace({ name: 'login' })
      }
    },
    onPrivateLocked: () => {
      // 私密區停用時不彈出 PIN 解鎖視窗
      if (!session.privateZoneEnabled) return
      session.lockPrivateZone()
      session.showPrivateUnlockModal = true
    },
    onReauthRequired: () => {
      session.markReauthRequired()
    },
    onWorkspaceNotSelected: () => {
      session.hasWorkspace = false
      if (router.currentRoute.value.name !== 'workspace-select') {
        void router.replace({ name: 'workspace-select' })
      }
    },
    onNotesServiceDisabled: () => {
      session.handleUnauthorized()
      if (router.currentRoute.value.name !== 'login' && router.currentRoute.value.name !== 'desktop-pair') {
        void router.replace({ name: 'login' })
      }
    }
  })

  app.use(router)
  app.mount('#app')
}

void bootstrap()
