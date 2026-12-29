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

/**
 * 複製到剪貼簿專用：把 Markdown autolink（<https://…>、<foo@bar.com>）還原成裸網址／信箱。
 *
 * prosemirror-markdown 序列化「文字＝href」的連結時寫成 autolink 形式，所見即所得畫面上
 * 看到的卻是裸網址；直接複製貼到瀏覽器、聊天或終端機就會多出一對 <>。
 * 只影響剪貼簿文字，不改筆記儲存內容（存檔仍是合法的 autolink）。
 *
 * fenced code block 與 inline code 內的字面 <…> 不動；
 * [文字](<url>) 的連結目的地也不動，避免含括號的網址被拆壞。
 *
 * 同理，文字裡的 < > 被序列化成 &lt; &gt;，複製時一併還原成畫面上看到的字元
 * （code 內不還原；代價是字面打的 &lt; 複製出來會變 <，序列化結果無法區分兩者）。
 */
export function cleanCopiedMarkdown(markdown: string): string {
  if (!markdown || (!markdown.includes('<') && !markdown.includes('&'))) return markdown
  const segments = markdown.split(/(```[\s\S]*?```)/g)
  return segments
    .map((seg, idx) => (idx % 2 === 1 ? seg : cleanCopiedSegment(seg)))
    .join('')
}

function cleanCopiedSegment(segment: string): string {
  // 一次掃描：inline code span（同長度 backtick 成對）原樣保留，只還原 code 外的 autolink
  return segment.replace(
    /(`+)[\s\S]*?\1|<([a-zA-Z][a-zA-Z0-9+.-]{1,31}:[^\s<>]+|[^\s<>@]+@[^\s<>@]+\.[^\s<>@]+)>|&(lt|gt);/g,
    (
      full: string,
      codeTicks: string | undefined,
      inner: string | undefined,
      entity: string | undefined,
      offset: number,
      whole: string
    ) => {
      if (codeTicks) return full
      if (entity) return entity === 'lt' ? '<' : '>'
      if (inner === undefined) return full
      const prev = offset > 0 ? whole[offset - 1] : ''
      // \\< 是跳脫的字面文字、](<url>) 是連結目的地、[<url>] 是連結文字／圖片 alt，都保留原樣
      if (prev === '\\' || prev === '(' || prev === '[') return full
      return inner
    }
  )
}
