/**
 * 純函數測試：node --experimental-strip-types --test src/markdownTransform.test.ts
 */
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { cleanCopiedMarkdown, restoreApiAssetsToRelative } from './markdownTransform.ts'

describe('cleanCopiedMarkdown', () => {
  it('裸網址 autolink 還原成畫面上看到的網址', () => {
    assert.equal(
      cleanCopiedMarkdown('<http://192.168.1.112:3030/admin/settings/auth-keys>'),
      'http://192.168.1.112:3030/admin/settings/auth-keys'
    )
  })

  it('句中多個 autolink（含 query）一起還原，其他 Markdown 不動', () => {
    assert.equal(
      cleanCopiedMarkdown(
        '**重點** 見 <https://example.com/a?x=1&y=2> 與 <https://example.com/b>，[文件](https://example.com/doc)'
      ),
      '**重點** 見 https://example.com/a?x=1&y=2 與 https://example.com/b，[文件](https://example.com/doc)'
    )
  })

  it('信箱 autolink 還原成裸信箱', () => {
    assert.equal(cleanCopiedMarkdown('聯絡 <foo@example.com>'), '聯絡 foo@example.com')
  })

  it('連結目的地 [文字](<url>) 不動，含括號網址不被拆壞', () => {
    const md = '[維基](<https://zh.wikipedia.org/wiki/A_(B)>)'
    assert.equal(cleanCopiedMarkdown(md), md)
  })

  it('inline code 與 fenced code block 內的字面 <…> 不動', () => {
    const inline = '寫法 `<https://example.com>` 是 autolink'
    assert.equal(cleanCopiedMarkdown(inline), inline)
    const fenced = '```md\n<https://example.com>\n```\n外面的 <https://example.com/a>'
    assert.equal(
      cleanCopiedMarkdown(fenced),
      '```md\n<https://example.com>\n```\n外面的 https://example.com/a'
    )
  })

  it('跳脫的字面文字與一般 HTML 標籤不動', () => {
    const md = '\\<https://example.com\\> 與 <div>標籤</div>'
    assert.equal(cleanCopiedMarkdown(md), md)
  })

  it('雙 backtick inline code 與圖片 alt 內的 <…> 不動', () => {
    const md = '``範例 `<https://example.com>` 結束`` ![<https://example.com>](attachments/a.png)'
    assert.equal(cleanCopiedMarkdown(md), md)
  })

  it('文字裡的 < > 不變成 &lt; &gt;，code 內不還原', () => {
    assert.equal(cleanCopiedMarkdown('a &lt; b &gt; c'), 'a < b > c')
    assert.equal(cleanCopiedMarkdown('`<div>` 與 &lt;tag&gt;'), '`<div>` 與 <tag>')
    const fenced = '```html\n&lt;div&gt;\n```'
    assert.equal(cleanCopiedMarkdown(fenced), fenced)
  })

  it('附件 API 網址（含 token）還原成相對路徑，不外洩到剪貼簿', () => {
    const api =
      'http://localhost:8080/api/assets?note=notes%2Fa.md&file=attachments%2Fpic.png&token=SECRET&pt=PRIVATE'
    assert.equal(restoreApiAssetsToRelative(`![圖](${api})`), '![圖](attachments/pic.png)')
    assert.equal(
      restoreApiAssetsToRelative(`[檔案.pdf](${api.replace('pic.png', 'doc.pdf')})`),
      '[檔案.pdf](attachments/doc.pdf)'
    )
  })

  it('沒有 autolink 時原樣回傳', () => {
    assert.equal(cleanCopiedMarkdown('一般文字 **粗體**'), '一般文字 **粗體**')
    assert.equal(cleanCopiedMarkdown(''), '')
  })
})
