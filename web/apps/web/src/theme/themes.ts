/**
 * 主題定義。
 *
 * 每個主題是一組 CSS 變數，會以 inline style 寫在 <html> 上：
 * - `--color-*`：覆寫 Tailwind 色票（white、slate、stone、zinc），所有既有的 bg-white、dark:bg-zinc-900 等 class 會跟著變。
 * - `--ws-*`：工作區的三欄背景、輸入框與文字顏色（對應 main.css 的預設值）。
 *
 * 亮色（light）與深色（dark）沒有覆寫，直接使用 main.css 的預設值。
 */

import type { MessageKey } from '@/i18n/messages'
import { t } from '@/i18n'

export type ThemeId = 'light' | 'dark' | 'sepia' | 'midnight' | 'forest'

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
    vars: {}
  },
  {
    id: 'dark',
    labelKey: 'theme.dark',
    dark: true,
    swatch: '#18181b',
    vars: {}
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
      '--ws-sep': '#c8b994'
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
      '--ws-sep': '#34456b'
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
      '--ws-sep': '#34503d'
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
