/**
 * 將 Markdown 內文中的相對路徑附件（例如 attachments/xxx.png）透明映射為後端預覽 URL，
 * 並在儲存時無損還原回相對路徑，確保與 Obsidian 100% 相容。
 */

export function rewriteRelativeAssetsToApi(
  markdown: string,
  resolveUrl?: (relPath: string) => string
): string {
  if (!markdown || !resolveUrl) return markdown

  // 略過 fenced code block 避免誤改程式碼範例中的字串
  const segments = markdown.split(/(```[\s\S]*?```)/g)
  return segments
    .map((seg, idx) => {
      if (idx % 2 === 1) return seg
      // 支援標準 ](attachments/...) 與 ](./attachments/...) 及 ](<attachments/...>)。
      // 檔名可含一層平衡括號（例如 TOEIC+(多益測驗)+成績單.jpg），不能在第一個 ")" 就停止，否則圖片會失效
      return seg.replace(
        /(\]\()(<)?((?:\.\/)?attachments\/(?:[^()<>]|\([^()<>]*\))+)(>)?(\))/gi,
        (_full, prefix: string, _open: string | undefined, rawRel: string, _close: string | undefined, suffix: string) => {
          const cleanRel = rawRel.replace(/^\.\//, '').trim()
          const apiUrl = resolveUrl(cleanRel)
          return `${prefix}${apiUrl}${suffix}`
        }
      )
    })
    .join('')
}

export function restoreApiAssetsToRelative(markdown: string): string {
  if (!markdown) return markdown

  const segments = markdown.split(/(```[\s\S]*?```)/g)
  return segments
    .map((seg, idx) => {
      if (idx % 2 === 1) return seg
      return seg.replace(
        /(\]\()([^)\s]*\/assets\?[^)\s]+)(\))/g,
        (full, prefix: string, urlStr: string, suffix: string) => {
          try {
            const qIdx = urlStr.indexOf('?')
            if (qIdx === -1) return full
            const params = new URLSearchParams(urlStr.slice(qIdx + 1))
            const relFile = params.get('file')
            if (!relFile) return full
            const formatted = /\s/.test(relFile) ? `<${relFile}>` : relFile
            return `${prefix}${formatted}${suffix}`
          } catch {
            return full
          }
        }
      )
    })
    .join('')
}
