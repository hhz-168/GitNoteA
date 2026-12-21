/**
 * 桌面配對授權頁（`pair.*`）。
 */
export const pairEn = {
  'pair.title': 'Authorize the desktop app',
  'pair.intro':
    'The desktop version of GitNoteA wants to use this service’s Git authorization. Once you confirm, the credentials go to the desktop app through a one-time pairing code.',
  'pair.missingCode': 'The pairing code is missing — go back to the desktop app and start again.',
  'pair.needLogin': 'Sign in to this git-note service first; you will come straight back here to finish.',
  'pair.goLogin': 'Sign in',
  'pair.chooseProvider': 'Choose a Git platform to sign in with:',
  'pair.signedInAs': 'Signed in as {name}',
  'pair.signedInProvider': 'Git platform: {provider}',
  'pair.signedInFallback': 'signed-in user',
  'pair.loginWithProvider': 'Sign in with {provider}',
  'pair.switchProvider': 'Need a different Git platform? Sign in with another one:',
  'pair.currentProvider': 'Current',
  'pair.grantBody':
    'The desktop app will receive this account’s Git credentials so it can read and write your Git notebooks directly.',
  'pair.missingCodeError': 'No pairing code — start the authorization again from the desktop app.',
  'pair.failed': 'Authorization failed, please try again',
  'pair.authorizing': 'Authorizing…',
  'pair.allow': 'Allow',
  'pair.done': 'Authorized',
  'pair.doneBody': 'Go back to the desktop app; it will finish connecting on its own. You can close this page now.',
  'pair.closePage': 'Close this page',
  'pair.closeHint': 'Your browser blocked closing this tab automatically — please close it manually.',

  'pair.serviceResponded': 'Service responded {status}',
  'pair.authTimeout': 'Authorization timed out; please try again'
} as const

export type PairKey = keyof typeof pairEn

export const pairZh: Record<PairKey, string> = {
  'pair.title': '授權桌面應用',
  'pair.intro':
    '桌面版 GitNoteA 想借用此服務的 Git 授權。確認後，授權憑證會經由一次性配對碼交給桌面應用。',
  'pair.missingCode': '缺少配對碼，請回到桌面應用重新發起授權。',
  'pair.needLogin': '請先登入此 git-note service，登入後會自動回到本頁完成授權。',
  'pair.goLogin': '前往登入',
  'pair.chooseProvider': '選擇要用哪個 Git 平台登入：',
  'pair.signedInAs': '目前登入：{name}',
  'pair.signedInProvider': 'Git 平台：{provider}',
  'pair.signedInFallback': '已登入使用者',
  'pair.loginWithProvider': '使用 {provider} 登入',
  'pair.switchProvider': '要用其他 Git 平台？改用下列平台登入：',
  'pair.currentProvider': '目前',
  'pair.grantBody': '桌面應用將取得此帳號目前的 Git 授權憑證，用來直接讀寫你的 Git 筆記庫。',
  'pair.missingCodeError': '缺少配對碼，請從桌面應用重新發起授權。',
  'pair.failed': '授權失敗，請重新嘗試',
  'pair.authorizing': '授權中…',
  'pair.allow': '允許授權',
  'pair.done': '已授權',
  'pair.doneBody': '請回到桌面應用，它會自動完成連線。現在可以關閉此頁。',
  'pair.closePage': '關閉此頁',
  'pair.closeHint': '瀏覽器不允許網頁自動關閉分頁，請手動關閉此分頁。',

  'pair.serviceResponded': 'service 回應 {status}',
  'pair.authTimeout': '授權逾時，請重新嘗試'
}
