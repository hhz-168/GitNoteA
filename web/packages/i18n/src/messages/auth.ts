/**
 * 登入／登出／連線精靈相關文案（`auth.*`、`logout.*`）。
 */
export const authEn = {
  'logout.title': 'Log out of this note system?',
  'logout.confirmText': 'This does not sign you out of GitHub / Gitea / GitLab. Sign out of those services separately if you want to.',
  'logout.unpushedWarning': 'Changes that are not pushed yet only exist on the server disk.',
  'logout.unpushedNotice': 'Note: changes that are not pushed yet only exist on the server disk.',
  'logout.dirty': '{count} uncommitted changes',
  'logout.ahead': '{count} commits waiting to be pushed',
  'logout.detail': '(currently {items})',
  'logout.confirm': 'Log out',
  'login.tagline': 'Markdown-native notebooks, synced through Git',
  'login.loadFailed': 'Could not load the sign-in settings',
  'login.gitUnavailable': 'The server cannot find the git command, so Git multi-user notebooks are disabled for now.',
  'login.withProvider': 'Sign in with {provider}',
  'login.noProvider': 'No sign-in provider is configured yet. Sign in with an administrator account and open System settings.',
  'login.admin': 'Administrator sign-in',
  'login.authOnlyTitle': 'Authorization service only',
  'login.authOnlyDesc':
    'This site is used only as a GitNoteA authorization service. Start authorization from the desktop or mobile app.',
  'login.poweredBy': 'Powered by HaoFuTech',
  'adminLogin.subtitle': 'Administrator sign-in',
  'adminLogin.hint': 'Use an administrator account to open System settings',
  'adminLogin.username': 'Account',
  'adminLogin.password': 'Password',
  'adminLogin.passwordPlaceholder': 'Enter the administrator password…',
  'adminLogin.submitting': 'Verifying…',
  'adminLogin.submit': 'Sign in to the admin console',
  'adminLogin.adminOnly': 'Local account sign-in is only for administrators opening System settings.',
  'adminLogin.failed': 'Sign-in failed',
  'adminLogin.invalidCredentials': 'Incorrect account or password.',
  'adminLogin.tooMany': 'Too many failed sign-in attempts. Try again in {seconds} seconds.',
  'adminLogin.withGit': 'Sign in with a Git account'
} as const

export type AuthKey = keyof typeof authEn

export const authZh: Record<AuthKey, string> = {
  'logout.title': '確定要登出此筆記系統嗎？',
  'logout.confirmText': '這不會登出 GitHub / Gitea / GitLab 等帳號，若要登出那些服務請自行操作。',
  'logout.unpushedWarning': '尚未 push 的修改只存在伺服器磁碟上。',
  'logout.unpushedNotice': '提醒：尚未 push 的修改只存在伺服器磁碟上。',
  'logout.dirty': '{count} 個未提交的修改',
  'logout.ahead': '{count} 個待 Push 的 Commit',
  'logout.detail': '（目前有 {items}）',
  'logout.confirm': '確定登出',
  'login.tagline': 'Markdown 原生 Git 同步雲端筆記本',
  'login.loadFailed': '載入登入設定失敗',
  'login.gitUnavailable': '伺服器尚未偵測到 git 指令，Git 多人筆記庫模式暫時停用。',
  'login.withProvider': '使用 {provider} 登入',
  'login.noProvider': '尚未設定登入平台，請使用管理員帳號進入系統設置。',
  'login.admin': '管理員登入',
  'login.authOnlyTitle': '目前僅提供授權服務',
  'login.authOnlyDesc':
    '此站僅作為 GitNoteA 授權服務，請由桌面或行動 App 開啟授權流程。',
  'login.poweredBy': '由 HaoFuTech 提供',
  'adminLogin.subtitle': '管理員登入',
  'adminLogin.hint': '使用管理員帳號進入系統設置',
  'adminLogin.username': '帳號',
  'adminLogin.password': '密碼',
  'adminLogin.passwordPlaceholder': '請輸入管理員密碼...',
  'adminLogin.submitting': '登入驗證中...',
  'adminLogin.submit': '登入管理後台',
  'adminLogin.adminOnly': '本機帳密登入僅供管理員進入系統設置',
  'adminLogin.failed': '登入失敗',
  'adminLogin.invalidCredentials': '帳號或密碼錯誤。',
  'adminLogin.tooMany': '登入失敗次數過多，請於 {seconds} 秒後再試。',
  'adminLogin.withGit': '用 Git 帳號登入'
}
