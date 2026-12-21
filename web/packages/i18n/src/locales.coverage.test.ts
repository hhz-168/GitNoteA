/**
 * 確保完整語系檔與英文權威表 key 完全對齊。
 * node --experimental-strip-types --test src/locales.coverage.test.ts
 */
import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { LOCALE_ORDER, messages, type Locale } from './messages.ts'

const FULL_LOCALES: Locale[] = LOCALE_ORDER.filter((l) => l !== 'en' && l !== 'zh-TW')

describe('locale catalog coverage', () => {
  const enKeys = Object.keys(messages.en).sort()

  for (const locale of FULL_LOCALES) {
    it(`${locale} has the same keys as en`, () => {
      const keys = Object.keys(messages[locale]).sort()
      assert.deepEqual(keys, enKeys)
    })

    it(`${locale} has no empty strings`, () => {
      for (const key of enKeys) {
        const value = messages[locale][key as keyof typeof messages.en]
        assert.ok(typeof value === 'string' && value.length > 0, `${locale} missing/empty: ${key}`)
      }
    })
  }
})
