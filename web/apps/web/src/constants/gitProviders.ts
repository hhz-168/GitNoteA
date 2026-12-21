/**
 * 桌面 PAT 直連的服務商選單（共用於連線精靈與 Git 連線頁）。
 *
 * 三大服務商：GitHub、GitLab、Gitea。
 * GitLab / Gitea 若為自架服務，直接修改「平台網址」即可；
 * 下方的「取得 Token」連結會依服務商與網址自動推算。
 */

import type { MessageKey } from '@/i18n/messages'

export type PatProviderType = 'github' | 'gitlab' | 'gitea'

export interface GitProviderPreset {
  id: 'github' | 'gitlab' | 'gitea'
  /** 送去後端的平台類型 */
  type: PatProviderType
  label: string
  baseUrl: string
  placeholder: string
  /** 權限提示的 i18n key（服務商固定文案，切換語系要跟著變） */
  scopeHintKey: MessageKey
}

export const GIT_PROVIDER_PRESETS: GitProviderPreset[] = [
  {
    id: 'github',
    type: 'github',
    label: 'GitHub',
    baseUrl: 'https://github.com',
    placeholder: 'https://github.com',
    scopeHintKey: 'gitProvider.github.scope'
  },
  {
    id: 'gitlab',
    type: 'gitlab',
    label: 'GitLab',
    baseUrl: 'https://gitlab.com',
    placeholder: 'https://gitlab.com',
    scopeHintKey: 'gitProvider.gitlab.scope'
  },
  {
    id: 'gitea',
    type: 'gitea',
    label: 'Gitea',
    baseUrl: 'https://gitea.com',
    placeholder: 'https://gitea.com or http://192.168.1.10:3000',
    scopeHintKey: 'gitProvider.gitea.scope'
  }
]

export function presetById(id: string): GitProviderPreset {
  return GIT_PROVIDER_PRESETS.find((p) => p.id === id) ?? GIT_PROVIDER_PRESETS[0]
}

/** 後端回傳的平台類型即選單項目。 */
export function presetIdFor(type: string): GitProviderPreset['id'] {
  const t = (type ?? '').toLowerCase()
  if (t === 'github' || t === 'gitlab' || t === 'gitea') return t
  return 'gitea'
}

/** 對應服務商的 Personal Access Token 建立頁；網址會跟著使用者輸入的平台網址變。 */
export function patTokenPageUrl(type: string, baseUrl: string): string {
  const base = baseUrl.trim().replace(/\/+$/, '')
  if (!base) return ''
  try {
    const u = new URL(base)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return ''
  } catch {
    return ''
  }
  switch ((type ?? '').toLowerCase()) {
    case 'github':
      return `${base}/settings/tokens`
    case 'gitlab':
      return `${base}/-/user_settings/personal_access_tokens`
    default:
      // Gitea / Forgejo 的存取權杖設定頁
      return `${base}/user/settings/applications`
  }
}
