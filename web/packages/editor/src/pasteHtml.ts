/**
 * 清理從網頁貼上的 HTML，讓內容以可讀結構進筆記。
 *
 * 電商/新聞網頁的 HTML 是巢狀 div + inline style + 版面表格，
 * 直接交給 ProseMirror schema 解析會散成一團：段落黏在一起、
 * 版面表格變成巨大 Markdown 表格、圖片與文字順序亂掉。
 * 這裡先把 HTML 正規化成編輯器懂的語意結構：
 * 段落、標題、清單、真正的資料表格、圖片、連結、粗體/斜體。
 * 筆記是 Markdown，無法保留網頁版面（Gmail 那種還原度做不到），
 * 目標是內容完整、順序正確、段落分明。
 */

const REMOVE_TAGS = [
  'script', 'style', 'iframe', 'form', 'input', 'button', 'select', 'textarea',
  'nav', 'svg', 'canvas', 'video', 'audio', 'source', 'link', 'meta', 'title',
  'noscript', 'object', 'embed'
]

const BLOCK_TAGS = new Set([
  'P', 'H1', 'H2', 'H3', 'H4', 'H5', 'H6', 'UL', 'OL', 'LI', 'TABLE',
  'BLOCKQUOTE', 'PRE', 'HR', 'FIGURE', 'DIV', 'SECTION', 'ARTICLE',
  'MAIN', 'HEADER', 'FOOTER', 'ASIDE', 'FIELDSET', 'ADDRESS', 'DL', 'DT', 'DD'
])

function hasBlockChild(el: Element): boolean {
  return Array.from(el.children).some((child) => BLOCK_TAGS.has(child.tagName))
}

function unwrap(el: Element) {
  const parent = el.parentNode
  if (!parent) return
  while (el.firstChild) parent.insertBefore(el.firstChild, el)
  parent.removeChild(el)
}

function renameTag(el: Element, tag: string): Element {
  const doc = el.ownerDocument
  const next = doc.createElement(tag)
  while (el.firstChild) next.appendChild(el.firstChild)
  el.replaceWith(next)
  return next
}

export function cleanPastedHtml(html: string): string {
  const doc = new DOMParser().parseFromString(html, 'text/html')
  const body = doc.body

  body.querySelectorAll(REMOVE_TAGS.join(',')).forEach((el) => el.remove())

  // 隱藏元素（輪播備用圖、彈窗、手機/桌面雙版面）不要進筆記
  body
    .querySelectorAll('[hidden], [aria-hidden="true"]')
    .forEach((el) => el.remove())
  body.querySelectorAll('[style]').forEach((el) => {
    const style = (el.getAttribute('style') ?? '').replace(/\s/g, '').toLowerCase()
    if (style.includes('display:none') || style.includes('visibility:hidden')) el.remove()
  })

  // 圖片：補 src（懶載入 data-src/srcset）、移除追蹤像素與無 src 的圖
  body.querySelectorAll('img').forEach((img) => {
    let src = img.getAttribute('src') ?? ''
    if (!src || src.startsWith('data:image/gif')) {
      src =
        img.getAttribute('data-src') ??
        img.getAttribute('data-original') ??
        (img.getAttribute('srcset') ?? '').split(',')[0]?.trim().split(/\s+/)[0] ??
        src
    }
    const w = Number(img.getAttribute('width') ?? 0)
    const h = Number(img.getAttribute('height') ?? 0)
    if (!src || (w > 0 && w <= 2 && h > 0 && h <= 2)) {
      img.remove()
      return
    }
    img.setAttribute('src', src)
    for (const attr of Array.from(img.attributes)) {
      if (!['src', 'alt'].includes(attr.name)) img.removeAttribute(attr.name)
    }
  })

  // 重複圖片只留第一張（輪播/縮圖列常重複同一張）；
  // 只在圖片異常多時啟用，避免誤刪筆記裡合法重複引用的同一張圖
  const allImgs = body.querySelectorAll('img')
  if (allImgs.length > 30) {
    const seenImgSrc = new Set<string>()
    allImgs.forEach((img) => {
      const src = img.getAttribute('src') ?? ''
      if (seenImgSrc.has(src)) img.remove()
      else seenImgSrc.add(src)
    })
  }

  // 連結：只留 http/https/mailto 與相對路徑，其餘拆掉只留文字
  body.querySelectorAll('a').forEach((a) => {
    const href = a.getAttribute('href') ?? ''
    if (!/^(https?:|mailto:|attachments\/|\/|#)/i.test(href)) {
      unwrap(a)
      return
    }
    for (const attr of Array.from(a.attributes)) {
      if (attr.name !== 'href') a.removeAttribute(attr.name)
    }
  })

  // 資料表格保留（含 Excel/Word 全 td 的表格）；版面表格拆成段落。
  // 資料表格判準：有 th，或每列欄數一致且儲存格不含區塊內容/圖片。
  // 由內而外處理巢狀表格，拆解時只取直接儲存格避免內容重複。
  const tables = Array.from(body.querySelectorAll('table')).sort((a, b) => {
    const depth = (el: Element) => {
      let d = 0
      let node: Element | null = el
      while (node?.parentElement) {
        d += 1
        node = node.parentElement
      }
      return d
    }
    return depth(b) - depth(a)
  })
  for (const table of tables) {
    if (!table.isConnected) continue
    const rows = Array.from((table as HTMLTableElement).rows)
    const cellCounts = rows.map((row) => row.cells.length)
    const consistent =
      rows.length > 0 && cellCounts.every((count) => count === cellCounts[0] && count > 0)
    const cells = rows.flatMap((row) => Array.from(row.cells))
    const hasBlockCell = cells.some(
      (cell) => hasBlockChild(cell) || cell.querySelector('img, table') !== null
    )
    const isDataTable =
      table.querySelector(':scope > thead th, :scope > tbody > tr > th, :scope > tr > th') !==
        null ||
      (consistent && !hasBlockCell)
    if (isDataTable) {
      cells.forEach((cell) => {
        cell.removeAttribute('style')
        cell.removeAttribute('class')
      })
      continue
    }
    const frag = doc.createDocumentFragment()
    cells.forEach((cell) => {
      const p = doc.createElement('p')
      while (cell.firstChild) p.appendChild(cell.firstChild)
      if (p.textContent?.trim() || p.querySelector('img')) frag.appendChild(p)
    })
    table.replaceWith(frag)
  }

  // 區塊容器：含區塊子元素就拆殼，純文字就變段落
  let changed = true
  while (changed) {
    changed = false
    const containers = body.querySelectorAll(
      'div, section, article, main, header, footer, aside, fieldset, address, figure, figcaption, center, dl, dt, dd'
    )
    for (const el of Array.from(containers)) {
      if (!el.isConnected) continue
      changed = true
      if (hasBlockChild(el)) unwrap(el)
      else if (el.textContent?.trim() || el.querySelector('img')) renameTag(el, 'p')
      else el.remove()
    }
  }

  // 行內容器拆殼（保留文字與強調標籤）
  body.querySelectorAll('span, font, small, big, u, label').forEach((el) => unwrap(el))

  // 清掉所有 style/class/id 等屬性（編輯器不需要，也避免存進筆記）
  body.querySelectorAll('*').forEach((el) => {
    for (const attr of Array.from(el.attributes)) {
      if (el.tagName === 'IMG' && ['src', 'alt'].includes(attr.name)) continue
      if (el.tagName === 'A' && attr.name === 'href') continue
      el.removeAttribute(attr.name)
    }
  })

  // 空段落與連續換行清理
  body.querySelectorAll('p, h1, h2, h3, h4, h5, h6, li, blockquote').forEach((el) => {
    if (!el.textContent?.trim() && !el.querySelector('img')) el.remove()
  })

  return body.innerHTML
}
