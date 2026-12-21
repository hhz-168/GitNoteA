/**
 * 階段 B：方向性 Lucide 圖示加上 rtl:rotate-180。
 * 用法：node web/packages/i18n/scripts/migrate-rtl-icons.mjs
 */
import fs from 'node:fs'
import path from 'node:path'

const roots = ['web/apps/web/src', 'web/packages/ui/src', 'web/packages/editor/src']
const icons = ['ArrowLeft', 'ChevronRight', 'ChevronLeft', 'ArrowRight']

function listFiles(dir, out = []) {
  for (const name of fs.readdirSync(dir)) {
    const p = path.join(dir, name)
    const st = fs.statSync(p)
    if (st.isDirectory()) listFiles(p, out)
    else if (name.endsWith('.vue')) out.push(p)
  }
  return out
}

let changed = 0
for (const root of roots) {
  for (const file of listFiles(root)) {
    const raw = fs.readFileSync(file, 'utf8')
    let next = raw
    for (const icon of icons) {
      const re = new RegExp(`<${icon}(\\s[^>]*?)\\bclass="([^"]*)"`, 'g')
      next = next.replace(re, (m, attrs, cls) => {
        if (/\brtl:rotate-180\b/.test(cls)) return m
        return `<${icon}${attrs}class="rtl:rotate-180 ${cls}"`
      })
    }
    if (next !== raw) {
      fs.writeFileSync(file, next)
      changed++
      console.log('updated', file.replace(/\\/g, '/'))
    }
  }
}
console.log('files changed', changed)
