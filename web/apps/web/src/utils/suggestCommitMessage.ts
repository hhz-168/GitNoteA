import type { GitChangedFile } from '@webnote/shared-types'
import { t } from '@webnote/i18n'

/** 從路徑推導筆記標題（去掉副檔名；與後端 mdnote fallback 一致） */
export function titleFromNotePath(path: string): string {
  const normalized = path.replace(/\\/g, '/')
  const base = normalized.split('/').pop() || normalized
  return base.replace(/\.md$/i, '') || base
}

/** 取得正文第一個 ATX 標題（#～######） */
export function firstAtxHeading(body: string): string {
  for (const rawLine of body.replace(/\r\n/g, '\n').split('\n')) {
    const trimmed = rawLine.trim()
    if (!trimmed.startsWith('#')) continue
    let level = 0
    while (level < trimmed.length && trimmed[level] === '#') level++
    if (level < 1 || level > 6) continue
    if (level < trimmed.length) {
      const ch = trimmed[level]
      if (ch !== ' ' && ch !== '\t') continue
    }
    let title = trimmed.slice(level).trim()
    title = title.replace(/[ \t#]+$/g, '').trim()
    if (title) return title
  }
  return ''
}

/**
 * 從完整 Markdown（可含 YAML frontmatter）提取標題。
 * 優先序：frontmatter `title:` → 正文第一個 ATX 標題 → 檔名（去掉 .md）
 */
export function extractNoteTitleFromMarkdown(markdown: string, pathFallback: string): string {
  const normalized = markdown.replace(/\r\n/g, '\n')
  let body = normalized
  let frontmatterTitle = ''

  if (normalized.startsWith('---\n')) {
    const rest = normalized.slice(4)
    const endIdx = rest.indexOf('\n---\n')
    if (endIdx >= 0) {
      const fmText = rest.slice(0, endIdx)
      body = rest.slice(endIdx + 5).replace(/^\n/, '')
      frontmatterTitle = readYamlTitle(fmText)
    } else if (rest.endsWith('\n---')) {
      const fmText = rest.slice(0, -4)
      body = ''
      frontmatterTitle = readYamlTitle(fmText)
    }
  }

  const fm = frontmatterTitle.trim()
  if (fm) return fm
  const atx = firstAtxHeading(body)
  if (atx) return atx
  return titleFromNotePath(pathFallback)
}

/** 簡易讀取 YAML frontmatter 的 title（僅處理常見單行字串，不引入完整 YAML parser） */
function readYamlTitle(fmText: string): string {
  for (const line of fmText.split('\n')) {
    const m = /^\s*title\s*:\s*(.*)\s*$/.exec(line)
    if (!m) continue
    let v = m[1].trim()
    if (
      (v.startsWith('"') && v.endsWith('"')) ||
      (v.startsWith("'") && v.endsWith("'"))
    ) {
      v = v.slice(1, -1)
    }
    return v.trim()
  }
  return ''
}

/**
 * 依未提交變更自動產生 Commit 訊息：
 * - 1 個 md：用筆記標題（檔案內標題優先）
 * - 2～3 個 md：`更新：A、B、C`
 * - 更多 md：`更新 N 個檔案（含 A、B）`
 * - 僅刪除／附件／非 md：`同步附件與刪除項目`
 *
 * @param titleByPath 可選：路徑 → 已解析的檔案內標題；缺漏時退回檔名
 */
export function suggestCommitMessage(
  files: GitChangedFile[] | null | undefined,
  titleByPath?: Record<string, string> | null
): string {
  const list = files ?? []
  if (list.length === 0) return ''

  const mdFiles = list.filter((f) => /\.md$/i.test(f.path.replace(/\\/g, '/')))
  if (mdFiles.length === 0) {
    return t('git.suggest.attachmentsOnly')
  }

  const titles = mdFiles.map((f) => {
    const fromMap = titleByPath?.[f.path]?.trim()
    if (fromMap) return fromMap
    // 相容不同斜線寫法
    const norm = f.path.replace(/\\/g, '/')
    const alt = titleByPath?.[norm]?.trim()
    if (alt) return alt
    return titleFromNotePath(f.path)
  })
  if (titles.length === 1) return titles[0]
  const sep = t('git.suggest.titleSep')
  if (titles.length <= 3) return t('git.suggest.multiTitles', { titles: titles.join(sep) })
  return t('git.suggest.manyFiles', {
    count: titles.length,
    titles: titles.slice(0, 2).join(sep)
  })
}

/** 判斷一鍵同步預覽會執行哪些步驟（以目前 status 為準；Fetch 後可能再更新） */
export function planSyncSteps(opts: {
  dirty: boolean
  behind: number
  ahead: number
}): { fetch: boolean; pull: boolean; commit: boolean; push: boolean } {
  const pull = opts.behind > 0
  const commit = opts.dirty
  // 既有 ahead、或即將 commit 後都會需要 Push
  const push = opts.ahead > 0 || commit
  return { fetch: true, pull, commit, push }
}
