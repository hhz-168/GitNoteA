/**
 * Git 同步面板（`git.*`）：Fetch／Pull／Commit／Push 的文案。
 *
 * Git 動詞一律保留英文（Fetch、Pull、Commit、Push），只有說明句翻譯——
 * 使用者在 GitHub／Gitea 上看到的就是這些字，翻成中文反而多一層對照成本。
 */
export const gitEn = {
  'git.title': 'Git sync',
  'git.subtitle': 'Manual steps: editing a note never commits or pushes by itself',
  'git.visibility.internal': 'Internal (visible to signed-in users)',
  'git.visibility.public': 'Public',
  'git.visibility.default': 'Public or internal',

  'git.reauth.text': 'The Git platform credential is no longer valid or was revoked. Authorize again to keep syncing.',
  'git.reauth.action': 'Authorize again',
  'git.unlinked.text': 'The remote account access for this notebook was removed, so Fetch / Pull / Push are paused. Local notes can still be edited.',
  'git.unlinked.action': 'Reconnect',
  'git.otherAccount.text': 'The active remote account is not the one this notebook belongs to. Switch back to that account before syncing.',
  'git.otherAccount.action': 'Switch account',

  'git.fetch.ok': 'Remote status updated (fetch)',
  'git.fetch.failed': 'Fetch failed',
  'git.pull.conflicts': 'Merged the remote changes, but {count} files produced conflict copies — please review them',
  'git.pull.upToDate': 'The notebook is already up to date',
  'git.pull.updated': 'Pulled remote changes ({count} files updated)',
  'git.pull.dirty': 'The working tree has uncommitted changes. Commit them first, or enable “Autostash before Pull”.',
  'git.pull.failed': 'Pull failed',
  'git.pull.working': 'Pulling…',

  'git.commit.ok': 'Commit created ({sha})',
  'git.commit.largeTitle': 'Files larger than 100 MB detected',
  'git.commit.largeBody': '{files}. GitHub rejects single files over 100 MB, so the Push may fail. Create the commit anyway?',
  'git.commit.largeConfirm': 'Commit anyway',
  'git.commit.failed': 'Commit failed',
  'git.commit.needMessage': 'Enter a commit message',
  'git.commit.placeholder': 'Commit message (commits every change at once)…',
  'git.commit.working': 'Committing…',
  'git.suggest.attachmentsOnly': 'Sync attachments and deletions',
  'git.suggest.multiTitles': 'Update: {titles}',
  'git.suggest.manyFiles': 'Update {count} files (incl. {titles})',
  'git.suggest.titleSep': ', ',

  'git.push.ok': 'Pushed to the remote notebook',
  'git.push.rejected': 'The remote has new commits, so the Push was rejected. Run Pull first to integrate them.',
  'git.push.failed': 'Push failed',
  'git.push.working': 'Pushing…',

  'git.conflicts.heading': 'These files conflicted during the merge; both versions were kept:',
  'git.conflicts.item': '{original} → local version saved as {copy}',

  'git.ahead': 'To push: {count} commits',
  'git.behind': '{count} new commits on the remote',
  'git.inSync': 'Fully in sync with the remote',
  'git.autostash': 'Autostash uncommitted changes before Pull',
  'git.largeWarning': 'Files over 100 MB (GitHub may reject the Push):',
  'git.changed.heading': 'Uncommitted changes ({count})',
  'git.changed.empty': 'The working tree is clean — nothing uncommitted',
  'git.switchNotebook': 'Switch notebook'
} as const

export type GitKey = keyof typeof gitEn

export const gitZh: Record<GitKey, string> = {
  'git.title': 'Git 同步管理',
  'git.subtitle': '進階分步操作：編輯筆記不會自動 Commit 或 Push',
  'git.visibility.internal': '組織內部（登入用戶可見）',
  'git.visibility.public': 'Public（公開）',
  'git.visibility.default': '公開或組織內部',

  'git.reauth.text': 'Git 平台授權已失效或被撤銷，請重新授權以繼續同步。',
  'git.reauth.action': '重新授權',
  'git.unlinked.text': '此筆記庫的遠端帳號授權已移除，Fetch／Pull／Push 已暫停；本機筆記仍可編輯。',
  'git.unlinked.action': '重新連線',
  'git.otherAccount.text': '目前啟用的遠端帳號與此筆記庫不同；請切換回該帳號後再同步。',
  'git.otherAccount.action': '前往切換',

  'git.fetch.ok': '已更新遠端狀態 (Fetch)',
  'git.fetch.failed': 'Fetch 失敗',
  'git.pull.conflicts': '已合併遠端變更，但有 {count} 個檔案產生衝突副本，請檢查',
  'git.pull.upToDate': '筆記庫已是最新狀態',
  'git.pull.updated': '已 Pull 遠端變更（更新 {count} 個檔案）',
  'git.pull.dirty': '工作區有尚未 Commit 的修改，請先提交變更或勾選「Pull 前先暫存 (Autostash)」',
  'git.pull.failed': 'Pull 失敗',
  'git.pull.working': 'Pull 中...',

  'git.commit.ok': '已建立 Commit ({sha})',
  'git.commit.largeTitle': '偵測到超過 100MB 的大型檔案',
  'git.commit.largeBody': '{files}。GitHub 限制單檔不可超過 100MB，Push 可能會被拒絕。確定仍要建立 Commit 嗎？',
  'git.commit.largeConfirm': '仍要 Commit',
  'git.commit.failed': 'Commit 失敗',
  'git.commit.needMessage': '請輸入 Commit 訊息',
  'git.commit.placeholder': '輸入 Commit 訊息（將一次提交全部變更）...',
  'git.commit.working': 'Commit 中...',
  'git.suggest.attachmentsOnly': '同步附件與刪除項目',
  'git.suggest.multiTitles': '更新：{titles}',
  'git.suggest.manyFiles': '更新 {count} 個檔案（含 {titles}）',
  'git.suggest.titleSep': '、',

  'git.push.ok': '已成功 Push 至遠端筆記庫',
  'git.push.rejected': '遠端已有新的 Commit，Push 被拒絕，請先執行 Pull 整合遠端變更',
  'git.push.failed': 'Push 失敗',
  'git.push.working': 'Push 中...',

  'git.conflicts.heading': '以下檔案在合併時發生衝突，已為您保留雙方版本：',
  'git.conflicts.item': '{original} → 本機版另存為 {copy}',

  'git.ahead': '待 Push：{count} 個 Commit',
  'git.behind': '遠端有 {count} 個新 Commit',
  'git.inSync': '與遠端完全同步',
  'git.autostash': 'Pull 前若工作區有未提交修改則自動暫存 (Autostash)',
  'git.largeWarning': '發現超過 100MB 的檔案（可能無法 Push 至 GitHub）：',
  'git.changed.heading': '未提交變更 ({count})',
  'git.changed.empty': '工作區目前乾淨，沒有尚未 Commit 的修改',
  'git.switchNotebook': '切換筆記庫'
}
