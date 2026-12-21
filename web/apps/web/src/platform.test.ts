/**
 * 純函數測試：node --experimental-strip-types --test src/platform.test.ts
 *
 * 這裡用假的 `window` 物件模擬宿主注入，不需要真的 Tauri 環境。
 */
import assert from 'node:assert/strict'
import { afterEach, beforeEach, describe, it } from 'node:test'
import {
  ApiBaseUnavailableError,
  apiBaseUrl,
  apiUrl,
  ensureApiReady,
  isNative,
  resetApiBaseCache,
  serverOrigin,
  waitForApiBase
} from './platform.ts'

type FakeWindow = {
  __WEBNOTE_API_BASE__?: string
  __WEBNOTE_NATIVE__?: boolean
  location: { origin: string }
}

function setWindow(next: FakeWindow | undefined) {
  if (next === undefined) {
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    delete (globalThis as any).window
    return
  }
  ;(globalThis as unknown as { window: FakeWindow }).window = next
}

const originalFetch = globalThis.fetch

beforeEach(() => {
  resetApiBaseCache()
  setWindow(undefined)
  globalThis.fetch = originalFetch
})

afterEach(() => {
  resetApiBaseCache()
  setWindow(undefined)
  globalThis.fetch = originalFetch
})

describe('apiBaseUrl / apiUrl', () => {
  it('web 模式（無 window）回傳同源相對路徑', () => {
    assert.equal(apiBaseUrl(), '')
    assert.equal(apiUrl('/notes'), '/api/v1/notes')
    assert.equal(apiUrl('notes'), '/api/v1/notes')
  })

  it('讀取宿主注入的位址並去除尾端斜線', () => {
    setWindow({ __WEBNOTE_API_BASE__: 'http://127.0.0.1:63540///' })
    assert.equal(apiBaseUrl(), 'http://127.0.0.1:63540')
    assert.equal(apiUrl('/assets?note=a.md'), 'http://127.0.0.1:63540/api/v1/assets?note=a.md')
  })

  it('空字串注入不影響同源行為', () => {
    setWindow({ __WEBNOTE_API_BASE__: '   ' })
    assert.equal(apiBaseUrl(), '')
    assert.equal(apiUrl('/notes'), '/api/v1/notes')
  })
})

describe('isNative', () => {
  it('未注入旗標時為 false', () => {
    setWindow({})
    assert.equal(isNative(), false)
  })

  it('宿主標記 __WEBNOTE_NATIVE__ 時為 true', () => {
    setWindow({ __WEBNOTE_NATIVE__: true })
    assert.equal(isNative(), true)
  })

  it('偵測到 __TAURI_INTERNALS__ 時為 true', () => {
    setWindow({})
    ;(globalThis as unknown as { window: Record<string, unknown> }).window.__TAURI_INTERNALS__ = {}
    assert.equal(isNative(), true)
  })

  it('沒有 window（SSR/測試）時為 false', () => {
    assert.equal(isNative(), false)
  })
})

describe('serverOrigin', () => {
  it('native 時指向 sidecar', () => {
    setWindow({ __WEBNOTE_NATIVE__: true, __WEBNOTE_API_BASE__: 'http://127.0.0.1:5000' })
    assert.equal(serverOrigin(), 'http://127.0.0.1:5000')
  })

  it('web 時回退到頁面 origin', () => {
    setWindow({ location: { origin: 'https://note.example.com/' } })
    assert.equal(serverOrigin(), 'https://note.example.com')
  })
})

describe('waitForApiBase', () => {
  it('web 模式立即回傳空字串，不做健檢', async () => {
    let called = 0
    globalThis.fetch = (async () => {
      called += 1
      throw new Error('should not be called')
    }) as typeof fetch

    assert.equal(await waitForApiBase(), '')
    assert.equal(called, 0)
  })

  it('native 模式等到注入後以健檢結果回傳', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true })
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      assert.equal(String(input), 'http://127.0.0.1:41234/api/v1/auth/providers')
      return new Response('{}', { status: 200 })
    }) as typeof fetch

    const timer = setTimeout(() => {
      setWindow({ __WEBNOTE_NATIVE__: true, __WEBNOTE_API_BASE__: 'http://127.0.0.1:41234' })
    }, 20)

    try {
      const base = await waitForApiBase({ attempts: 10, intervalMs: 10 })
      assert.equal(base, 'http://127.0.0.1:41234')
    } finally {
      clearTimeout(timer)
    }
  })

  it('native 模式逾時丟 ApiBaseUnavailableError', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true })
    await assert.rejects(
      () => waitForApiBase({ attempts: 2, intervalMs: 5 }),
      (err: unknown) => err instanceof ApiBaseUnavailableError
    )
  })

  it('sidecar 尚未接受連線時持續重試', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true, __WEBNOTE_API_BASE__: 'http://127.0.0.1:41235' })
    let calls = 0
    globalThis.fetch = (async () => {
      calls += 1
      if (calls < 3) throw new TypeError('connection refused')
      return new Response('{}', { status: 200 })
    }) as typeof fetch

    const base = await waitForApiBase({ attempts: 5, intervalMs: 5 })
    assert.equal(base, 'http://127.0.0.1:41235')
    assert.equal(calls, 3)
  })

  it('可被 AbortSignal 取消', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true })
    const controller = new AbortController()
    const promise = waitForApiBase({ attempts: 5, intervalMs: 50, signal: controller.signal })
    controller.abort()
    await assert.rejects(promise, (err: unknown) => err instanceof Error && err.name === 'AbortError')
  })
})

describe('ensureApiReady', () => {
  it('成功後快取，不再重複健檢', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true, __WEBNOTE_API_BASE__: 'http://127.0.0.1:41236' })
    let calls = 0
    globalThis.fetch = (async () => {
      calls += 1
      return new Response('{}', { status: 200 })
    }) as typeof fetch

    assert.equal(await ensureApiReady(), 'http://127.0.0.1:41236')
    assert.equal(await ensureApiReady(), 'http://127.0.0.1:41236')
    assert.equal(calls, 1)
  })

  it('並行呼叫只觸發一次健檢', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true, __WEBNOTE_API_BASE__: 'http://127.0.0.1:41237' })
    let calls = 0
    globalThis.fetch = (async () => {
      calls += 1
      await new Promise((r) => setTimeout(r, 10))
      return new Response('{}', { status: 200 })
    }) as typeof fetch

    const results = await Promise.all([ensureApiReady(), ensureApiReady(), ensureApiReady()])
    assert.deepEqual(results, ['http://127.0.0.1:41237', 'http://127.0.0.1:41237', 'http://127.0.0.1:41237'])
    assert.equal(calls, 1)
  })

  it('失敗不快取，重試可成功', async () => {
    setWindow({ __WEBNOTE_NATIVE__: true })
    await assert.rejects(() => ensureApiReady({ attempts: 1, intervalMs: 1 }))

    setWindow({ __WEBNOTE_NATIVE__: true, __WEBNOTE_API_BASE__: 'http://127.0.0.1:41238' })
    globalThis.fetch = (async () => new Response('{}', { status: 200 })) as typeof fetch
    assert.equal(await ensureApiReady({ attempts: 1, intervalMs: 1 }), 'http://127.0.0.1:41238')
  })
})
