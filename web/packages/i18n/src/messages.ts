/**
 * 全站文案的聚合點，也是 i18n 的「權威表」所在。
 *
 * 為什麼不用 `vue-i18n`：這個 App 只需要「查表＋{佔位符}＋即時切換」三件事。
 * 為了那三件事拉一個 40KB 的套件、再讓測試與 `vue-tsc` 多一層套件型別，
 * 成本高於收益。架構刻意保持「查表」的形狀，之後真要換 `vue-i18n`，
 * 把 `t()` 的實作換掉即可，呼叫端不必動。
 *
 * 規則：
 * - 英文是權威表：`MessageKey` 由所有模組的英文 key 聯集推導；`zh-TW` 仍以
 *   各模組 `Record<keyof typeof xxxEn, string>` 對齊，少翻一條 `vue-tsc` 就紅。
 * - 其他完整語系檔（`locales/*.ts`）以覆蓋測試確保 key 齊全。
 * - 佔位符寫 `{name}`，由 `t('key', { name })` 代入。
 * - 專有名詞（Git／Clone／Fetch／Push／Open）不翻：本專案介面本來就以英文
 *   保留 Git 動作名詞（同步面板的 Fetch／Pull／Push、卡片上的「已 Clone」徽章）。
 */
import { commonEn, commonZh } from './messages/common.ts'
import { settingsEn, settingsZh } from './messages/settings.ts'
import { authEn, authZh } from './messages/auth.ts'
import { officeEn, officeZh } from './messages/office.ts'
import { workspaceEn, workspaceZh } from './messages/workspace.ts'
import { gitEn, gitZh } from './messages/git.ts'
import { noteEn, noteZh } from './messages/note.ts'
import { workbenchEn, workbenchZh } from './messages/workbench.ts'
import { setupEn, setupZh } from './messages/setup.ts'
import { shareEn, shareZh } from './messages/share.ts'
import { syncEn, syncZh } from './messages/sync.ts'
import { trashEn, trashZh } from './messages/trash.ts'
import { pairEn, pairZh } from './messages/pair.ts'
import { adminEn, adminZh } from './messages/admin.ts'
import { listEn, listZh } from './messages/list.ts'
import { editorEn, editorZh } from './messages/editor.ts'
import { zhCN } from './locales/zh-CN.ts'
import { ja } from './locales/ja.ts'
import { ko } from './locales/ko.ts'
import { es } from './locales/es.ts'
import { fr } from './locales/fr.ts'
import { de } from './locales/de.ts'
import { ptBR } from './locales/pt-BR.ts'
import { it } from './locales/it.ts'
import { ru } from './locales/ru.ts'
import { id } from './locales/id.ts'
import { nl } from './locales/nl.ts'
import { tr } from './locales/tr.ts'
import { vi } from './locales/vi.ts'
import { th } from './locales/th.ts'
import { pl } from './locales/pl.ts'
import { ar } from './locales/ar.ts'

export type Locale =
  | 'zh-TW'
  | 'zh-CN'
  | 'en'
  | 'ja'
  | 'ko'
  | 'es'
  | 'fr'
  | 'de'
  | 'pt-BR'
  | 'it'
  | 'ru'
  | 'id'
  | 'nl'
  | 'tr'
  | 'vi'
  | 'th'
  | 'pl'
  | 'ar'

/** 語言選單要顯示的名字，一律用該語言自己的寫法。 */
export const LOCALE_LABELS: Record<Locale, string> = {
  'zh-TW': '繁體中文（臺灣）',
  'zh-CN': '简体中文',
  en: 'English',
  ja: '日本語',
  ko: '한국어',
  es: 'Español',
  fr: 'Français',
  de: 'Deutsch',
  'pt-BR': 'Português (Brasil)',
  it: 'Italiano',
  ru: 'Русский',
  id: 'Bahasa Indonesia',
  nl: 'Nederlands',
  tr: 'Türkçe',
  vi: 'Tiếng Việt',
  th: 'ไทย',
  pl: 'Polski',
  ar: 'العربية'
}

/** 設定頁選單順序（跟隨系統除外）。 */
export const LOCALE_ORDER: readonly Locale[] = [
  'zh-TW',
  'zh-CN',
  'en',
  'ja',
  'ko',
  'es',
  'fr',
  'de',
  'pt-BR',
  'it',
  'ru',
  'id',
  'nl',
  'tr',
  'vi',
  'th',
  'pl',
  'ar'
]

const en = {
  ...commonEn,
  ...settingsEn,
  ...authEn,
  ...officeEn,
  ...workspaceEn,
  ...gitEn,
  ...noteEn,
  ...workbenchEn,
  ...setupEn,
  ...shareEn,
  ...syncEn,
  ...trashEn,
  ...pairEn,
  ...adminEn,
  ...listEn,
  ...editorEn
}

const zhTW = {
  ...commonZh,
  ...settingsZh,
  ...authZh,
  ...officeZh,
  ...workspaceZh,
  ...gitZh,
  ...noteZh,
  ...workbenchZh,
  ...setupZh,
  ...shareZh,
  ...syncZh,
  ...trashZh,
  ...pairZh,
  ...adminZh,
  ...listZh,
  ...editorZh
}

/** 所有可用 key 的聯集（型別檢查用；打錯 key 會在 `vue-tsc` 就被擋下）。 */
export type MessageKey = keyof typeof en

export const messages: Record<Locale, Record<MessageKey, string>> = {
  en,
  'zh-TW': zhTW,
  'zh-CN': zhCN as Record<MessageKey, string>,
  ja: ja as Record<MessageKey, string>,
  ko: ko as Record<MessageKey, string>,
  es: es as Record<MessageKey, string>,
  fr: fr as Record<MessageKey, string>,
  de: de as Record<MessageKey, string>,
  'pt-BR': ptBR as Record<MessageKey, string>,
  it: it as Record<MessageKey, string>,
  ru: ru as Record<MessageKey, string>,
  id: id as Record<MessageKey, string>,
  nl: nl as Record<MessageKey, string>,
  tr: tr as Record<MessageKey, string>,
  vi: vi as Record<MessageKey, string>,
  th: th as Record<MessageKey, string>,
  pl: pl as Record<MessageKey, string>,
  ar: ar as Record<MessageKey, string>
}
