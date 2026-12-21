/**
 * 從繁中權威表產簡中（OpenCC tw→cn）。
 *
 * 用法（在 packages/i18n）：
 *   node --experimental-strip-types ./scripts/gen-zh-CN.ts
 */
import * as OpenCC from 'opencc-js'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { messages } from '../src/messages.ts'

const root = path.dirname(fileURLToPath(import.meta.url))
const converter = OpenCC.Converter({ from: 'tw', to: 'cn' })
const zhTW = messages['zh-TW']
const zhCN: Record<string, string> = {}
for (const [k, v] of Object.entries(zhTW)) {
  zhCN[k] = converter(v)
}

const keys = Object.keys(zhCN).sort()
const body = keys.map((k) => `  ${JSON.stringify(k)}: ${JSON.stringify(zhCN[k])}`).join(',\n')
const out = `/** Generated from zh-TW via OpenCC (tw→cn). Re-run: node --experimental-strip-types ./scripts/gen-zh-CN.ts */\nexport const zhCN = {\n${body}\n} as const\n`
const dest = path.join(root, '../src/locales/zh-CN.ts')
fs.writeFileSync(dest, out)
console.log(`wrote ${dest} (${keys.length} keys)`)
