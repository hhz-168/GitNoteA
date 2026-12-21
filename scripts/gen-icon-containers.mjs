// 把 src-tauri/icons 的 PNG 打包成 Windows .ico 與 macOS .icns。
// 用法：node scripts/gen-icon-containers.mjs
//
// 兩者都支援內嵌 PNG（ICO 自 Vista 起、ICNS 自 10.7 起），因此不需要影像處理依賴。
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const iconsDir = join(here, '..', 'src-tauri', 'icons')

const readPng = (name) => readFileSync(join(iconsDir, name))
// macOS 圖示走 Apple HIG 格線（四周留透明邊，避免 Dock 裡比別家 App 大一圈），
// 位於 icons/macos/。
const readMacPng = (name) => readFileSync(join(iconsDir, 'macos', name))

/** ICO：header + 每個尺寸一筆 entry（PNG 壓縮），256 以 0 表示。 */
function buildIco(entries) {
  const header = Buffer.alloc(6)
  header.writeUInt16LE(0, 0) // reserved
  header.writeUInt16LE(1, 2) // type = icon
  header.writeUInt16LE(entries.length, 4)

  const dir = Buffer.alloc(16 * entries.length)
  let offset = header.length + dir.length
  entries.forEach(({ size, png }, index) => {
    const base = index * 16
    dir.writeUInt8(size >= 256 ? 0 : size, base + 0)
    dir.writeUInt8(size >= 256 ? 0 : size, base + 1)
    dir.writeUInt8(0, base + 2) // palette
    dir.writeUInt8(0, base + 3) // reserved
    dir.writeUInt16LE(1, base + 4) // color planes
    dir.writeUInt16LE(32, base + 6) // bits per pixel
    dir.writeUInt32LE(png.length, base + 8)
    dir.writeUInt32LE(offset, base + 12)
    offset += png.length
  })

  return Buffer.concat([header, dir, ...entries.map((entry) => entry.png)])
}

/** ICNS：magic + 總長度，之後是 type/length/payload 的序列。 */
function buildIcns(entries) {
  const chunks = entries.map(({ type, png }) => {
    const head = Buffer.alloc(8)
    head.write(type, 0, 4, 'ascii')
    head.writeUInt32BE(png.length + 8, 4)
    return Buffer.concat([head, png])
  })
  const body = Buffer.concat(chunks)
  const head = Buffer.alloc(8)
  head.write('icns', 0, 4, 'ascii')
  head.writeUInt32BE(body.length + 8, 4)
  return Buffer.concat([head, body])
}

const ico = buildIco([
  { size: 16, png: readPng('icon-16.png') },
  { size: 32, png: readPng('icon-32.png') },
  { size: 48, png: readPng('icon-48.png') },
  { size: 64, png: readPng('icon-64.png') },
  { size: 128, png: readPng('icon-128.png') },
  { size: 256, png: readPng('icon-256.png') }
])

const icns = buildIcns([
  { type: 'ic11', png: readMacPng('icon-32.png') }, // 16x16@2x
  { type: 'ic12', png: readMacPng('icon-64.png') }, // 32x32@2x
  { type: 'ic07', png: readMacPng('icon-128.png') },
  { type: 'ic13', png: readMacPng('icon-256.png') }, // 128x128@2x
  { type: 'ic08', png: readMacPng('icon-256.png') },
  { type: 'ic09', png: readMacPng('icon-512.png') },
  { type: 'ic10', png: readMacPng('icon-1024.png') }
])

writeFileSync(join(iconsDir, 'icon.ico'), ico)
writeFileSync(join(iconsDir, 'icon.icns'), icns)

console.log(`icon.ico  ${ico.length} bytes`)
console.log(`icon.icns ${icns.length} bytes`)
