/**
 * 純函數測試：node --experimental-strip-types --test src/copyImage.test.ts
 */
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { buildCopiedImageRepresentations } from './copyImage.ts'

describe('buildCopiedImageRepresentations', () => {
  it('相對路徑圖片的 Markdown 與 HTML 格式', () => {
    assert.deepEqual(buildCopiedImageRepresentations('attachments/pic.png', '風景'), {
      markdown: '![風景](attachments/pic.png)',
      html: '<img src="attachments/pic.png" alt="風景">'
    })
  })

  it('alt 與網址中的特殊字元正確跳脫', () => {
    const reps = buildCopiedImageRepresentations('attachments/a (1).png', 'x[y] "z" & <w>')
    assert.equal(reps.markdown, '![x\\[y\\] "z" & <w>](<attachments/a (1).png>)')
    assert.equal(
      reps.html,
      '<img src="attachments/a (1).png" alt="x[y] &quot;z&quot; &amp; &lt;w&gt;">'
    )
  })
})
