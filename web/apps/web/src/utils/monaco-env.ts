/**
 * Monaco worker 環境（Vite）。只載入通用 editor worker：
 * Diff 唯讀展示不需要各語言 language service。
 */
import editorWorker from 'monaco-editor/editor/editor.worker?worker'

let configured = false

export function ensureMonacoEnvironment(): void {
  if (configured || typeof self === 'undefined') return
  ;(self as typeof self & { MonacoEnvironment?: { getWorker: () => Worker } }).MonacoEnvironment = {
    getWorker() {
      return new editorWorker()
    }
  }
  configured = true
}

export function monacoThemeFromDom(): 'vs' | 'vs-dark' {
  return document.documentElement.classList.contains('dark') ? 'vs-dark' : 'vs'
}
