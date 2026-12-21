/**
 * 純函數測試：node --experimental-strip-types --test src/detect.test.ts
 *
 * 這裡只驗「作業系統語系 → 我們支援的語系」這條對應。
 * 刻意不 import `./index.ts`：那支會拉進 Vue，node 直跑測試沒必要為此付代價。
 */
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { normalizeLocale, pickLocale } from './detect.ts'

describe('normalizeLocale', () => {
  it('繁體字地區 → zh-TW', () => {
    assert.equal(normalizeLocale('zh-TW'), 'zh-TW')
    assert.equal(normalizeLocale('zh-Hant-TW'), 'zh-TW')
    assert.equal(normalizeLocale('zh-Hant'), 'zh-TW')
    assert.equal(normalizeLocale('zh-HK'), 'zh-TW')
    assert.equal(normalizeLocale('zh-MO'), 'zh-TW')
    assert.equal(normalizeLocale('zh_TW'), 'zh-TW')
  })

  it('簡體中文 → zh-CN', () => {
    assert.equal(normalizeLocale('zh-CN'), 'zh-CN')
    assert.equal(normalizeLocale('zh-Hans'), 'zh-CN')
    assert.equal(normalizeLocale('zh-Hans-CN'), 'zh-CN')
    assert.equal(normalizeLocale('zh-SG'), 'zh-CN')
    assert.equal(normalizeLocale('zh'), 'zh-CN')
  })

  it('英文變體 → en', () => {
    assert.equal(normalizeLocale('en'), 'en')
    assert.equal(normalizeLocale('en-US'), 'en')
    assert.equal(normalizeLocale('en-GB'), 'en')
    assert.equal(normalizeLocale('EN_us'), 'en')
  })

  it('日文／韓文 → ja／ko', () => {
    assert.equal(normalizeLocale('ja'), 'ja')
    assert.equal(normalizeLocale('ja-JP'), 'ja')
    assert.equal(normalizeLocale('ko'), 'ko')
    assert.equal(normalizeLocale('ko-KR'), 'ko')
  })

  it('西／法／德／葡 → es／fr／de／pt-BR', () => {
    assert.equal(normalizeLocale('es'), 'es')
    assert.equal(normalizeLocale('es-MX'), 'es')
    assert.equal(normalizeLocale('fr'), 'fr')
    assert.equal(normalizeLocale('fr-FR'), 'fr')
    assert.equal(normalizeLocale('de'), 'de')
    assert.equal(normalizeLocale('de-DE'), 'de')
    assert.equal(normalizeLocale('pt-BR'), 'pt-BR')
    assert.equal(normalizeLocale('pt'), 'pt-BR')
    assert.equal(normalizeLocale('pt-PT'), 'pt-BR')
  })

  it('義／俄／印尼 → it／ru／id', () => {
    assert.equal(normalizeLocale('it'), 'it')
    assert.equal(normalizeLocale('it-IT'), 'it')
    assert.equal(normalizeLocale('ru'), 'ru')
    assert.equal(normalizeLocale('ru-RU'), 'ru')
    assert.equal(normalizeLocale('id'), 'id')
    assert.equal(normalizeLocale('id-ID'), 'id')
    assert.equal(normalizeLocale('in'), 'id')
    assert.equal(normalizeLocale('in-ID'), 'id')
  })

  it('荷／土／越／泰／波 → nl／tr／vi／th／pl', () => {
    assert.equal(normalizeLocale('nl'), 'nl')
    assert.equal(normalizeLocale('nl-NL'), 'nl')
    assert.equal(normalizeLocale('tr'), 'tr')
    assert.equal(normalizeLocale('tr-TR'), 'tr')
    assert.equal(normalizeLocale('vi'), 'vi')
    assert.equal(normalizeLocale('vi-VN'), 'vi')
    assert.equal(normalizeLocale('th'), 'th')
    assert.equal(normalizeLocale('th-TH'), 'th')
    assert.equal(normalizeLocale('pl'), 'pl')
    assert.equal(normalizeLocale('pl-PL'), 'pl')
  })

  it('阿拉伯語 → ar', () => {
    assert.equal(normalizeLocale('ar'), 'ar')
    assert.equal(normalizeLocale('ar-SA'), 'ar')
    assert.equal(normalizeLocale('ar-EG'), 'ar')
    assert.equal(normalizeLocale('AR_sa'), 'ar')
  })

  it('其他語言與空值 → null（呼叫端據此落到英文）', () => {
    assert.equal(normalizeLocale('sv'), null)
    assert.equal(normalizeLocale('uk-UA'), null)
    assert.equal(normalizeLocale('he'), null)
    assert.equal(normalizeLocale(''), null)
    assert.equal(normalizeLocale(undefined), null)
    assert.equal(normalizeLocale(null), null)
  })
})

describe('pickLocale', () => {
  it('取第一個支援的語系，忽略前面不支援的', () => {
    assert.equal(pickLocale(['sv-SE', 'uk-UA', 'zh-TW', 'en-US']), 'zh-TW')
  })

  it('偏好順序優先於清單後面的語系', () => {
    assert.equal(pickLocale(['en-US', 'zh-TW']), 'en')
    assert.equal(pickLocale(['es-ES', 'fr-FR']), 'es')
    assert.equal(pickLocale(['it-IT', 'ru-RU']), 'it')
    assert.equal(pickLocale(['nl-NL', 'tr-TR']), 'nl')
    assert.equal(pickLocale(['ar-SA', 'en-US']), 'ar')
  })

  it('全部都不支援 → null', () => {
    assert.equal(pickLocale(['sv-SE', 'uk-UA']), null)
    assert.equal(pickLocale([]), null)
  })
})
