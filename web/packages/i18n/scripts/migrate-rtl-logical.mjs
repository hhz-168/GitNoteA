/**
 * 階段 B：把 Tailwind／CSS 的物理左右改成邏輯屬性。
 * 用法（repo 根目錄）：node web/packages/i18n/scripts/migrate-rtl-logical.mjs
 *
 * - 跳過 <script>（避免改到 getBoundingClientRect 的 left 座標等）
 * - 以「整段非 script」處理，避開巢狀 <template> 提早截斷
 * - 裝置安全區 --app-inset-left/right 維持物理（刻意還原）
 * - CSS 的 left:/right:（lightbox 邊／視窗座標）不動
 */
import fs from 'node:fs'
import path from 'node:path'

const roots = ['web/apps/web/src', 'web/packages/ui/src', 'web/packages/editor/src']

function listFiles(dir, out = []) {
  for (const name of fs.readdirSync(dir)) {
    const p = path.join(dir, name)
    const st = fs.statSync(p)
    if (st.isDirectory()) listFiles(p, out)
    else if (/\.(vue|css)$/.test(name)) out.push(p)
  }
  return out
}

function transformClasses(s) {
  return s
    .replace(/rounded-tl-/g, 'rounded-ss-')
    .replace(/rounded-tr-/g, 'rounded-se-')
    .replace(/rounded-bl-/g, 'rounded-es-')
    .replace(/rounded-br-/g, 'rounded-ee-')
    .replace(/rounded-l-/g, 'rounded-s-')
    .replace(/rounded-r-/g, 'rounded-e-')
    .replace(/text-left/g, 'text-start')
    .replace(/text-right/g, 'text-end')
    .replace(/scroll-ml-/g, 'scroll-ms-')
    .replace(/scroll-mr-/g, 'scroll-me-')
    .replace(/scroll-pl-/g, 'scroll-ps-')
    .replace(/scroll-pr-/g, 'scroll-pe-')
    .replace(/border-l-/g, 'border-s-')
    .replace(/border-r-/g, 'border-e-')
    .replace(/(^|[\s"'`\[:])border-l(?=[\s"'`\]])/g, '$1border-s')
    .replace(/(^|[\s"'`\[:])border-r(?=[\s"'`\]])/g, '$1border-e')
    .replace(/(^|[\s"'`\[:])(-?)ml-/g, '$1$2ms-')
    .replace(/(^|[\s"'`\[:])(-?)mr-/g, '$1$2me-')
    .replace(/(^|[\s"'`\[:])(-?)pl-/g, '$1$2ps-')
    .replace(/(^|[\s"'`\[:])(-?)pr-/g, '$1$2pe-')
    .replace(/(^|[\s"'`\[:])-left-/g, '$1-start-')
    .replace(/(^|[\s"'`\[:])left-/g, '$1start-')
    .replace(/(^|[\s"'`\[:])-right-/g, '$1-end-')
    .replace(/(^|[\s"'`\[:])right-/g, '$1end-')
}

function transformCss(s) {
  return s
    .replace(/padding-left:/g, 'padding-inline-start:')
    .replace(/padding-right:/g, 'padding-inline-end:')
    .replace(/margin-left:/g, 'margin-inline-start:')
    .replace(/margin-right:/g, 'margin-inline-end:')
    .replace(/border-left:/g, 'border-inline-start:')
    .replace(/border-right:/g, 'border-inline-end:')
    .replace(/text-align:\s*left/g, 'text-align: start')
    .replace(/text-align:\s*right/g, 'text-align: end')
    .replace(/float:\s*left/g, 'float: inline-start')
    .replace(/float:\s*right/g, 'float: inline-end')
    .replace(/linear-gradient\(to right,/g, 'linear-gradient(to inline-end,')
    .replace(/linear-gradient\(to left,/g, 'linear-gradient(to inline-start,')
    // 安全區維持物理左右
    .replace(/padding-inline-start: var\(--app-inset-left/g, 'padding-left: var(--app-inset-left')
    .replace(/padding-inline-end: var\(--app-inset-right/g, 'padding-right: var(--app-inset-right')
}

function transformOutsideScript(raw) {
  const scripts = []
  const masked = raw.replace(/<script\b[^>]*>[\s\S]*?<\/script>/gi, (m) => {
    scripts.push(m)
    return `\0SCRIPT${scripts.length - 1}\0`
  })
  let next = transformClasses(masked)
  next = transformCss(next)
  next = next
    .replace(/paddingLeft:/g, 'paddingInlineStart:')
    .replace(/paddingRight:/g, 'paddingInlineEnd:')
    .replace(/marginLeft:/g, 'marginInlineStart:')
    .replace(/marginRight:/g, 'marginInlineEnd:')
  return next.replace(/\0SCRIPT(\d+)\0/g, (_, i) => scripts[Number(i)])
}

let changed = 0
for (const root of roots) {
  for (const file of listFiles(root)) {
    const raw = fs.readFileSync(file, 'utf8')
    const next = file.endsWith('.css') ? transformCss(raw) : transformOutsideScript(raw)
    if (next !== raw) {
      fs.writeFileSync(file, next)
      changed++
      console.log('updated', file.replace(/\\/g, '/'))
    }
  }
}
console.log('files changed', changed)
