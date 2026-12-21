/// <reference types="vite/client" />

declare module '*.vue' {
  import type { DefineComponent } from 'vue'
  const component: DefineComponent<Record<string, unknown>, Record<string, unknown>, unknown>
  export default component
}

/**
 * 建置時注入的版本資訊（見 `vite.config.ts` 的 `define`）。
 * 型別宣告放這裡，`app-info.ts` 才不需要各自宣告一次。
 */
declare const __APP_VERSION__: string
declare const __APP_BUILD__: string
declare const __APP_BUILT_AT__: string
