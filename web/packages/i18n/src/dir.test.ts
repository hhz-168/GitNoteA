/**
 * node --experimental-strip-types --test src/dir.test.ts
 */
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { dirForLangTag, isRtlLangTag } from './dir.ts'

describe('dirForLangTag', () => {
  it('阿拉伯／希伯來／波斯／烏爾都 → rtl', () => {
    assert.equal(dirForLangTag('ar'), 'rtl')
    assert.equal(dirForLangTag('ar-SA'), 'rtl')
    assert.equal(dirForLangTag('he-IL'), 'rtl')
    assert.equal(dirForLangTag('fa'), 'rtl')
    assert.equal(dirForLangTag('ur-PK'), 'rtl')
  })

  it('其餘與空值 → ltr', () => {
    assert.equal(dirForLangTag('en'), 'ltr')
    assert.equal(dirForLangTag('zh-TW'), 'ltr')
    assert.equal(dirForLangTag('ja-JP'), 'ltr')
    assert.equal(dirForLangTag(''), 'ltr')
    assert.equal(dirForLangTag(undefined), 'ltr')
    assert.equal(dirForLangTag(null), 'ltr')
  })
})

describe('isRtlLangTag', () => {
  it('matches dirForLangTag', () => {
    assert.equal(isRtlLangTag('ar-EG'), true)
    assert.equal(isRtlLangTag('de'), false)
  })
})
