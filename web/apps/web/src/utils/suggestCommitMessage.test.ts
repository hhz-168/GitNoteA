/**
 * 純函數測試：node --experimental-strip-types --test src/utils/suggestCommitMessage.test.ts
 */
import assert from 'node:assert/strict'
import { describe, it, before } from 'node:test'
import { setLocalePreference } from '@webnote/i18n'
import {
  extractNoteTitleFromMarkdown,
  firstAtxHeading,
  suggestCommitMessage,
  titleFromNotePath
} from './suggestCommitMessage.ts'

describe('titleFromNotePath', () => {
  it('strips .md and directory', () => {
    assert.equal(titleFromNotePath('保險/我的保險.md'), '我的保險')
  })
})

describe('firstAtxHeading', () => {
  it('returns first ATX heading text', () => {
    assert.equal(firstAtxHeading('前言\n\n# Hello World\n\n## 次級'), 'Hello World')
  })

  it('ignores hash without space', () => {
    assert.equal(firstAtxHeading('#not-heading\n# 真的'), '真的')
  })
})

describe('extractNoteTitleFromMarkdown', () => {
  it('prefers frontmatter title', () => {
    const md = `---
title: YAML標題
---

# 正文標題
`
    assert.equal(extractNoteTitleFromMarkdown(md, '檔名.md'), 'YAML標題')
  })

  it('uses ATX when no frontmatter title', () => {
    const md = `---
tags:
  - a
---

## 次級標題

內容
`
    assert.equal(extractNoteTitleFromMarkdown(md, '檔名.md'), '次級標題')
  })

  it('falls back to filename', () => {
    assert.equal(extractNoteTitleFromMarkdown('只有段落\n', '資料夾/筆記名稱.md'), '筆記名稱')
  })

  it('supports quoted yaml title', () => {
    const md = `---
title: "quoted title"
---

# other
`
    assert.equal(extractNoteTitleFromMarkdown(md, 'x.md'), 'quoted title')
  })
})

describe('suggestCommitMessage', () => {
  before(() => {
    setLocalePreference('zh-TW')
  })

  it('single md uses title map', () => {
    assert.equal(
      suggestCommitMessage([{ path: 'a/foo.md', status: 'modified' }], { 'a/foo.md': '真實標題' }),
      '真實標題'
    )
  })

  it('2-3 md joins titles', () => {
    assert.equal(
      suggestCommitMessage(
        [
          { path: 'a.md', status: 'modified' },
          { path: 'b.md', status: 'added' }
        ],
        { 'a.md': '甲', 'b.md': '乙' }
      ),
      '更新：甲、乙'
    )
  })

  it('many md summarizes with first two titles', () => {
    const files = ['a.md', 'b.md', 'c.md', 'd.md'].map((path) => ({
      path,
      status: 'modified' as const
    }))
    assert.equal(
      suggestCommitMessage(files, { 'a.md': '甲', 'b.md': '乙', 'c.md': '丙', 'd.md': '丁' }),
      '更新 4 個檔案（含 甲、乙）'
    )
  })

  it('non-md only', () => {
    assert.equal(
      suggestCommitMessage([{ path: 'attachments/x.png', status: 'added' }]),
      '同步附件與刪除項目'
    )
  })

  it('falls back to filename when title missing', () => {
    assert.equal(
      suggestCommitMessage([{ path: 'nb/note-file.md', status: 'modified' }]),
      'note-file'
    )
  })

  it('uses English templates when locale is en', () => {
    setLocalePreference('en')
    assert.equal(
      suggestCommitMessage([{ path: 'attachments/x.png', status: 'added' }]),
      'Sync attachments and deletions'
    )
    assert.equal(
      suggestCommitMessage(
        [
          { path: 'a.md', status: 'modified' },
          { path: 'b.md', status: 'added' }
        ],
        { 'a.md': 'Alpha', 'b.md': 'Beta' }
      ),
      'Update: Alpha, Beta'
    )
    setLocalePreference('zh-TW')
  })
})
