/**
 * 一鍵同步預覽（`sync.*`）。分步面板的文案在 `git.*`。
 */
export const syncEn = {
  'sync.title': 'One-click sync preview',
  'sync.vaultFallback': 'Notebook',
  'sync.largeTitle': 'Files over 100 MB detected',
  'sync.largeBody':
    '{list}. GitHub rejects any single file over 100 MB, so the push may be refused. Commit anyway?',
  'sync.largeOk': 'Commit anyway',
  'sync.needMessage': 'Enter a commit message',
  'sync.step.fetching': 'Fetching…',
  'sync.step.pulling': 'Pulling (autostash)…',
  'sync.step.committing': 'Committing…',
  'sync.step.pushing': 'Pushing…',
  'sync.conflictsCreated': 'Merged the remote changes, but {count} files produced conflict copies — please review',
  'sync.dirtyWorktree':
    'The working tree still has uncommitted changes and autostash could not finish. Open the advanced panel and resolve it manually.',
  'sync.commitCancelled': 'Commit cancelled',
  'sync.pushRejected':
    'The remote has new commits, so the push was rejected. Open the advanced panel, pull first, then retry.',
  'sync.doneWithConflicts': 'Sync finished (conflict copies were created — please review)',
  'sync.upToDate': 'Your notebook is already up to date',
  'sync.done': 'Sync finished',
  'sync.failed': 'Sync failed',
  'sync.openAdvanced': 'Open the advanced panel',
  'sync.conflictHeading': 'Merge conflict: a conflict copy was saved',
  'sync.stepsHeading': 'Steps that will run',
  'sync.step.fetch': 'Fetch the remote state',
  'sync.step.pull': 'Pull remote updates (autostash)',
  'sync.step.commit': 'Commit local changes',
  'sync.step.push': 'Push to the remote',
  'sync.step.none': 'Nothing else to do (already in sync)',
  'sync.looksInSync': 'This already looks in sync; a fetch will confirm before anything else runs.',
  'sync.filesHeading': 'Files to commit ({count})',
  'sync.noChanges': 'No uncommitted changes',
  'sync.commitMessage': 'Commit message (editable)',
  'sync.commitPlaceholder': 'Auto-generated commit message',
  'sync.useAdvanced': 'Use advanced step-by-step controls',
  'sync.syncing': 'Syncing…',
  'sync.confirm': 'Sync now'
} as const

export type SyncKey = keyof typeof syncEn

export const syncZh: Record<SyncKey, string> = {
  'sync.title': '一鍵同步預覽',
  'sync.vaultFallback': '筆記庫',
  'sync.largeTitle': '偵測到超過 100MB 的大型檔案',
  'sync.largeBody':
    '{list}。GitHub 限制單檔不可超過 100MB，Push 可能會被拒絕。確定仍要建立 Commit 嗎？',
  'sync.largeOk': '仍要 Commit',
  'sync.needMessage': '請輸入 Commit 訊息',
  'sync.step.fetching': '正在 Fetch…',
  'sync.step.pulling': '正在 Pull（Autostash）…',
  'sync.step.committing': '正在 Commit…',
  'sync.step.pushing': '正在 Push…',
  'sync.conflictsCreated': '已合併遠端變更，但有 {count} 個檔案產生衝突副本，請檢查',
  'sync.dirtyWorktree':
    '工作區有尚未 Commit 的修改，且 Autostash 未能完成。請開啟進階面板手動處理。',
  'sync.commitCancelled': '已取消 Commit',
  'sync.pushRejected': '遠端已有新的 Commit，Push 被拒絕。請開啟進階面板先 Pull 再重試。',
  'sync.doneWithConflicts': '同步完成（含衝突副本，請檢查）',
  'sync.upToDate': '筆記庫已是最新狀態',
  'sync.done': '同步完成',
  'sync.failed': '同步失敗',
  'sync.openAdvanced': '開啟進階面板',
  'sync.conflictHeading': '合併衝突：已另存衝突副本',
  'sync.stepsHeading': '將執行的步驟',
  'sync.step.fetch': 'Fetch 遠端狀態',
  'sync.step.pull': 'Pull 遠端更新（Autostash）',
  'sync.step.commit': 'Commit 本機變更',
  'sync.step.push': 'Push 至遠端',
  'sync.step.none': '無需進一步操作（已同步）',
  'sync.looksInSync': '目前看起來已與遠端同步；仍會先 Fetch 確認。',
  'sync.filesHeading': '將提交的檔案（{count}）',
  'sync.noChanges': '沒有未提交變更',
  'sync.commitMessage': 'Commit 訊息（可編輯）',
  'sync.commitPlaceholder': '自動產生的 Commit 訊息',
  'sync.useAdvanced': '改用進階分步操作',
  'sync.syncing': '同步中…',
  'sync.confirm': '確認同步'
}
