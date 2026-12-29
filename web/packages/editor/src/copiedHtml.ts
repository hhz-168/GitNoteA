/**
 * 複製出去的 HTML 加上 inline style。
 *
 * 編輯器畫面靠 CSS class 排版，序列化出的 HTML 只有語意標籤；
 * 貼到 Gmail/Word 時沒有我們的 CSS，標題、表格、程式碼、引言全散掉。
 * 這裡依標籤補上接近編輯器外觀的 inline style，讓外部程式還原度接近畫面。
 */
const TAG_STYLES: Record<string, string> = {
  H1: 'font-size:28px;font-weight:700;line-height:1.3;margin:16px 0 8px',
  H2: 'font-size:23px;font-weight:700;line-height:1.35;margin:16px 0 8px',
  H3: 'font-size:19px;font-weight:700;line-height:1.4;margin:14px 0 6px',
  H4: 'font-size:16px;font-weight:700;line-height:1.4;margin:12px 0 6px',
  H5: 'font-size:14px;font-weight:700;line-height:1.4;margin:10px 0 4px',
  H6: 'font-size:13px;font-weight:700;line-height:1.4;margin:10px 0 4px',
  P: 'margin:0 0 10px;line-height:1.7',
  UL: 'margin:0 0 10px;padding-left:24px;line-height:1.7',
  OL: 'margin:0 0 10px;padding-left:24px;line-height:1.7',
  LI: 'margin:2px 0;line-height:1.7',
  BLOCKQUOTE:
    'margin:0 0 10px;padding:4px 14px;border-left:3px solid #d0d7de;color:#57606a;line-height:1.7',
  PRE: 'margin:0 0 10px;padding:12px;background:#f6f8fa;border-radius:6px;font-family:Consolas,Menlo,monospace;font-size:13px;line-height:1.5;white-space:pre-wrap',
  CODE: 'font-family:Consolas,Menlo,monospace;font-size:13px;background:#eff1f3;border-radius:4px;padding:1px 5px',
  TABLE: 'border-collapse:collapse;margin:0 0 12px',
  TH: 'border:1px solid #d0d7de;padding:6px 12px;background:#f6f8fa;font-weight:700;text-align:left',
  TD: 'border:1px solid #d0d7de;padding:6px 12px',
  HR: 'border:none;border-top:1px solid #d0d7de;margin:16px 0',
  IMG: 'max-width:100%;height:auto',
  A: 'color:#0969da;text-decoration:underline'
}

/** 把序列化出的 DOM 轉成帶 inline style 的 HTML 字串 */
export function styledCopiedHtml(dom: HTMLElement): string {
  const clone = dom.cloneNode(true) as HTMLElement
  const apply = (el: Element) => {
    const style = TAG_STYLES[el.tagName]
    if (style && !el.getAttribute('style')) el.setAttribute('style', style)
    // PRE 裡的 CODE 不要再疊一層底色
    if (el.tagName === 'PRE') {
      el.querySelectorAll('code').forEach((code) => code.removeAttribute('style'))
    }
  }
  clone.querySelectorAll('*').forEach(apply)
  return (
    '<div style="font-family:-apple-system,BlinkMacSystemFont,Segoe UI,Microsoft JhengHei,sans-serif;' +
    'font-size:15px;line-height:1.7;color:#1f2328">' +
    clone.innerHTML +
    '</div>'
  )
}
