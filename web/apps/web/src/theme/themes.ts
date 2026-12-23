/**
 * 主題定義。
 *
 * 每個主題是一組 CSS 變數，會以 inline style 寫在 <html> 上：
 * - `--color-*`：覆寫 Tailwind 色票（white、slate、stone、zinc），所有既有的 bg-white、dark:bg-zinc-900 等 class 會跟著變。
 * - `--ws-*`：工作區的三欄背景、輸入框與文字顏色（對應 main.css 的預設值）。
 *
 * 亮色（light）與深色（dark）的顏色沒有覆寫，直接使用 main.css 的預設值。
 *
 * `--icon-*`：圖示風格（線條粗細／雙色填色／光暈），由 main.css 的
 * `svg.lucide` 規則讀取。純呈現層，不影響圖示元件的邏輯與事件。
 */

import type { MessageKey } from '@/i18n/messages'
import { t } from '@/i18n'

export type ThemeId =
  | 'light'
  | 'dark'
  | 'sepia'
  | 'midnight'
  | 'forest'
  | 'sakura'
  | 'ocean'
  | 'lavender'
  | 'sunset'
  | 'amoled'

export interface ThemeDef {
  id: ThemeId
  /** 顯示名稱的文案 key（切換語系時跟著換） */
  labelKey: MessageKey
  /** 是否為深色系：會加上 .dark class，讓 dark: 變體與 Naive UI 深色元件生效 */
  dark: boolean
  /** 主題選單中的色塊 */
  swatch: string
  vars: Record<string, string>
}

export const THEMES: ThemeDef[] = [
  {
    id: 'light',
    labelKey: 'theme.light',
    dark: false,
    swatch: '#fbfaf7',
    vars: {
      '--icon-stroke-width': '1.75',
      '--icon-fill': 'none',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'dark',
    labelKey: 'theme.dark',
    dark: true,
    swatch: '#18181b',
    vars: {
      '--icon-stroke-width': '2',
      '--icon-fill': 'none',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'sepia',
    labelKey: 'theme.sepia',
    dark: false,
    swatch: '#f1e9d3',
    vars: {
      '--color-white': '#fdf9ee',
      '--color-slate-50': '#f8f3e4',
      '--color-slate-100': '#f1ead6',
      '--color-slate-200': '#e3d9bf',
      '--color-slate-700': '#4a4032',
      '--color-slate-800': '#3b3327',
      '--color-slate-900': '#2e271d',
      '--color-stone-200': '#e0d6bd',
      '--ws-sidebar': '#efe6cf',
      '--ws-list': '#f5efdc',
      '--ws-header': '#f1e9d3',
      '--ws-detail': '#fdf9ee',
      '--ws-input': '#fffcf2',
      '--ws-text': '#3b3327',
      '--ws-muted': '#8a7d66',
      '--ws-row-active': '#fffdf5',
      '--ws-row-hover': 'rgba(255, 250, 235, 0.7)',
      '--ws-title': '#3b3327',
      '--ws-date': '#9a8c72',
      '--ws-nb': '#6d5f4a',
      '--ws-sep': '#c8b994',
      '--icon-stroke-width': '1.6',
      '--icon-fill': 'rgba(180, 140, 70, 0.18)',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'midnight',
    labelKey: 'theme.midnight',
    dark: true,
    swatch: '#0f1830',
    vars: {
      '--color-zinc-950': '#0a1020',
      '--color-zinc-900': '#0f1830',
      '--color-zinc-800': '#1a2644',
      '--color-zinc-700': '#26335a',
      '--color-zinc-200': '#d6def0',
      '--color-zinc-100': '#e6ecf9',
      '--color-zinc-50': '#f2f5fc',
      '--ws-sidebar': '#0f1830',
      '--ws-list': '#111c36',
      '--ws-header': '#0d1729',
      '--ws-detail': '#0a1020',
      '--ws-input': '#16223f',
      '--ws-text': '#d6def0',
      '--ws-muted': '#7d8db3',
      '--ws-row-active': '#16223f',
      '--ws-row-hover': 'rgba(255, 255, 255, 0.04)',
      '--ws-title': '#e6ecf9',
      '--ws-date': '#6f7fa6',
      '--ws-nb': '#9aa9cc',
      '--ws-sep': '#34456b',
      '--icon-stroke-width': '1.75',
      '--icon-fill': 'rgba(96, 140, 255, 0.16)',
      '--icon-filter': 'drop-shadow(0 0 3px rgba(96, 140, 255, 0.35))'
    }
  },
  {
    id: 'forest',
    labelKey: 'theme.forest',
    dark: true,
    swatch: '#0e1a13',
    vars: {
      '--color-zinc-950': '#09130e',
      '--color-zinc-900': '#0e1a13',
      '--color-zinc-800': '#18291f',
      '--color-zinc-700': '#26392d',
      '--color-zinc-200': '#d4e6d8',
      '--color-zinc-100': '#e3f1e6',
      '--color-zinc-50': '#f0f8f2',
      '--ws-sidebar': '#0e1a13',
      '--ws-list': '#101d15',
      '--ws-header': '#0b160f',
      '--ws-detail': '#09130e',
      '--ws-input': '#152a1e',
      '--ws-text': '#d4e6d8',
      '--ws-muted': '#7f9c88',
      '--ws-row-active': '#152a1e',
      '--ws-row-hover': 'rgba(255, 255, 255, 0.04)',
      '--ws-title': '#e3f1e6',
      '--ws-date': '#6e8a76',
      '--ws-nb': '#9fbaa6',
      '--ws-sep': '#34503d',
      '--icon-stroke-width': '2.1',
      '--icon-fill': 'rgba(90, 180, 120, 0.16)',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'sakura',
    labelKey: 'theme.sakura',
    dark: false,
    swatch: '#fbe9ef',
    vars: {
      '--color-white': '#fff7f9',
      '--color-slate-50': '#fdf0f3',
      '--color-slate-100': '#fbe9ef',
      '--color-slate-200': '#f3d3dd',
      '--color-slate-700': '#5b3a44',
      '--color-slate-800': '#4a2e38',
      '--color-slate-900': '#3a232c',
      '--color-stone-200': '#f0d0da',
      '--ws-sidebar': '#f9e3ea',
      '--ws-list': '#fceef2',
      '--ws-header': '#fbe9ef',
      '--ws-detail': '#fff7f9',
      '--ws-input': '#fffbfd',
      '--ws-text': '#4a2e38',
      '--ws-muted': '#a06b7a',
      '--ws-row-active': '#ffffff',
      '--ws-row-hover': 'rgba(255, 240, 245, 0.75)',
      '--ws-title': '#4a2e38',
      '--ws-date': '#b38594',
      '--ws-nb': '#7d4f5e',
      '--ws-sep': '#e3b3c2',
      '--icon-stroke-width': '2.3',
      '--icon-fill': 'rgba(236, 120, 160, 0.28)',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'ocean',
    labelKey: 'theme.ocean',
    dark: false,
    swatch: '#e2f0f2',
    vars: {
      '--color-white': '#f5fbfc',
      '--color-slate-50': '#eaf4f6',
      '--color-slate-100': '#e2f0f2',
      '--color-slate-200': '#c6dde2',
      '--color-slate-700': '#274b54',
      '--color-slate-800': '#1d3d45',
      '--color-slate-900': '#163038',
      '--color-stone-200': '#c2dade',
      '--ws-sidebar': '#d9ecef',
      '--ws-list': '#e6f2f4',
      '--ws-header': '#e2f0f2',
      '--ws-detail': '#f5fbfc',
      '--ws-input': '#fbfeff',
      '--ws-text': '#1d3d45',
      '--ws-muted': '#5f828c',
      '--ws-row-active': '#ffffff',
      '--ws-row-hover': 'rgba(235, 248, 250, 0.75)',
      '--ws-title': '#1d3d45',
      '--ws-date': '#7596a0',
      '--ws-nb': '#3d626d',
      '--ws-sep': '#a8c8cf',
      '--icon-stroke-width': '1.6',
      '--icon-fill': 'rgba(45, 160, 180, 0.2)',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'lavender',
    labelKey: 'theme.lavender',
    dark: false,
    swatch: '#ece7f7',
    vars: {
      '--color-white': '#faf8fd',
      '--color-slate-50': '#f1edfa',
      '--color-slate-100': '#ece7f7',
      '--color-slate-200': '#d9d0ee',
      '--color-slate-700': '#453a63',
      '--color-slate-800': '#382e52',
      '--color-slate-900': '#2b2340',
      '--color-stone-200': '#d5cbe9',
      '--ws-sidebar': '#e4ddf3',
      '--ws-list': '#eeeaf8',
      '--ws-header': '#ece7f7',
      '--ws-detail': '#faf8fd',
      '--ws-input': '#fdfcff',
      '--ws-text': '#382e52',
      '--ws-muted': '#7e72a3',
      '--ws-row-active': '#ffffff',
      '--ws-row-hover': 'rgba(244, 240, 252, 0.75)',
      '--ws-title': '#382e52',
      '--ws-date': '#968bb5',
      '--ws-nb': '#5d4f85',
      '--ws-sep': '#bfb2de',
      '--icon-stroke-width': '2',
      '--icon-fill': 'rgba(140, 110, 220, 0.3)',
      '--icon-filter': 'none'
    }
  },
  {
    id: 'sunset',
    labelKey: 'theme.sunset',
    dark: true,
    swatch: '#241417',
    vars: {
      '--color-zinc-950': '#1a0f12',
      '--color-zinc-900': '#241417',
      '--color-zinc-800': '#38222a',
      '--color-zinc-700': '#4d3038',
      '--color-zinc-200': '#f0dcd4',
      '--color-zinc-100': '#f7e8e0',
      '--color-zinc-50': '#fdf3ec',
      '--ws-sidebar': '#241417',
      '--ws-list': '#2b191d',
      '--ws-header': '#201114',
      '--ws-detail': '#1a0f12',
      '--ws-input': '#332026',
      '--ws-text': '#f0dcd4',
      '--ws-muted': '#b08a84',
      '--ws-row-active': '#332026',
      '--ws-row-hover': 'rgba(255, 255, 255, 0.04)',
      '--ws-title': '#f7e8e0',
      '--ws-date': '#9d7973',
      '--ws-nb': '#c8a29a',
      '--ws-sep': '#5d3a40',
      '--icon-stroke-width': '2.2',
      '--icon-fill': 'rgba(245, 140, 80, 0.22)',
      '--icon-filter': 'drop-shadow(0 0 3px rgba(245, 140, 80, 0.35))'
    }
  },
  {
    id: 'amoled',
    labelKey: 'theme.amoled',
    dark: true,
    swatch: '#000000',
    vars: {
      '--color-zinc-950': '#000000',
      '--color-zinc-900': '#050505',
      '--color-zinc-800': '#141414',
      '--color-zinc-700': '#262626',
      '--color-zinc-200': '#e8e8e8',
      '--color-zinc-100': '#f4f4f4',
      '--color-zinc-50': '#ffffff',
      '--ws-sidebar': '#050505',
      '--ws-list': '#0a0a0a',
      '--ws-header': '#050505',
      '--ws-detail': '#000000',
      '--ws-input': '#121212',
      '--ws-text': '#e8e8e8',
      '--ws-muted': '#9a9a9a',
      '--ws-row-active': '#161616',
      '--ws-row-hover': 'rgba(255, 255, 255, 0.05)',
      '--ws-title': '#f4f4f4',
      '--ws-date': '#8a8a8a',
      '--ws-nb': '#bcbcbc',
      '--ws-sep': '#333333',
      '--icon-stroke-width': '1.5',
      '--icon-fill': 'none',
      '--icon-filter': 'drop-shadow(0 0 2px rgba(255, 255, 255, 0.25))'
    }
  }
]

const ALL_OVERRIDE_KEYS = Array.from(new Set(THEMES.flatMap((theme) => Object.keys(theme.vars))))

export function getTheme(id: string): ThemeDef {
  return THEMES.find((theme) => theme.id === id) ?? THEMES[0]
}

/** 目前語系下的主題顯示名稱（樣板直接呼叫，切換語系會重新求值）。 */
export function themeLabel(id: string): string {
  return t(getTheme(id).labelKey)
}

/** 套用主題到 <html>：切換 .dark、data-theme，並覆寫 CSS 變數 */
export function applyTheme(id: string) {
  const theme = getTheme(id)
  const root = document.documentElement
  root.classList.toggle('dark', theme.dark)
  root.dataset.theme = theme.id
  root.style.colorScheme = theme.dark ? 'dark' : 'light'
  for (const key of ALL_OVERRIDE_KEYS) root.style.removeProperty(key)
  for (const [key, value] of Object.entries(theme.vars)) root.style.setProperty(key, value)

  // Android：狀態列／導覽列的圖示顏色由原生控制，必須跟主題同步，
  // 否則深色主題會變成「黑底黑字」（淺色主題則是白底白字）。
  const bridge = (window as unknown as {
    GitNoteASystemBars?: { setDark?: (dark: boolean) => void }
  }).GitNoteASystemBars
  bridge?.setDark?.(theme.dark)
}

/**
 * 首次載入時的預設主題：沿用舊版的 vueuse 深淺色設定（vueuse-color-scheme），
 * 沒有紀錄時依系統偏好決定。
 */
export function defaultThemeId(): ThemeId {
  try {
    const legacy = localStorage.getItem('vueuse-color-scheme')
    if (legacy === 'dark') return 'dark'
    if (legacy === 'light') return 'light'
  } catch {
    // 忽略無法存取 localStorage 的情況
  }
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}
