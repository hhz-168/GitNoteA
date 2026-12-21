import type {
  AdminOAuthProvider,
  AdminOAuthProviderListResponse,
  AdminOAuthProviderPatchPayload,
  AdminOAuthProviderUpsertPayload,
  AdminSystemSettings,
  AdminSystemSettingsUpdatePayload,
  AttachmentInfo,
  AuthCheckResponse,
  AuthLoginRequest,
  AuthLoginResponse,
  AuthProvidersResponse,
  CloneJobInfo,
  CloneJobsStateResponse,
  CreateRepoPayload,
  CreateSharePayload,
  GitCommitResponse,
  GitFileDiffResponse,
  GitPullResponse,
  GitPushResponse,
  GitStatusResponse,
  GitConnectionsResponse,
  DesktopPairAuthorizeResult,
  KnownUserInfo,
  LocalConnectPayload,
  LocalConnectionResponse,
  LocalServicePairPollResponse,
  LocalServicePairStartResponse,
  LocalVaultInfo,
  MoveNotePayload,
  NotebookNode,
  NoteDetail,
  NoteListQuery,
  OfficeEditorResponse,
  OfficeOpenerInfo,
  PaginatedNotes,
  PrivateUnlockResponse,
  RemoteRepoInfo,
  RepoBranchesResponse,
  RestoreTrashResult,
  SaveNotePayload,
  SearchHit,
  ShareGroupInfo,
  ShareGroupMemberInfo,
  ShareInfo,
  ShareListResponse,
  SSEMessage,
  SelectWorkspaceResult,
  SystemStatusResponse,
  TagStat,
  TrashItem,
  VaultSwitchJob,
  WorkspaceReposResponse,
  WorkspaceSummary,
  ImportNotesReport,
  ImportUploadSession
} from '@webnote/shared-types'

import { apiUrl, ensureApiReady, isNative } from '../platform'

export class ApiError extends Error {
  status: number
  code?: string
  warnings?: string[]
  /** 後端錯誤回應的完整 JSON（例如 409 CLONE_IN_PROGRESS 附帶的 activeJob） */
  data?: Record<string, unknown>

  constructor(
    message: string,
    status: number,
    code?: string,
    warnings?: string[],
    data?: Record<string, unknown>
  ) {
    super(message)
    this.status = status
    this.code = code
    this.warnings = warnings
    this.data = data
  }
}

let getAuthTokenFn: () => string | null = () => null
let getPrivateTokenFn: () => string | null = () => null
let onUnauthorizedFn: () => void = () => {}
let onPrivateLockedFn: () => void = () => {}
let onReauthRequiredFn: () => void = () => {}
let onWorkspaceNotSelectedFn: () => void = () => {}
let onNotesServiceDisabledFn: () => void = () => {}

export function configureApiAuth(opts: {
  getAuthToken: () => string | null
  getPrivateToken: () => string | null
  onUnauthorized: () => void
  onPrivateLocked: () => void
  onReauthRequired?: () => void
  onWorkspaceNotSelected?: () => void
  onNotesServiceDisabled?: () => void
}) {
  getAuthTokenFn = opts.getAuthToken
  getPrivateTokenFn = opts.getPrivateToken
  onUnauthorizedFn = opts.onUnauthorized
  onPrivateLockedFn = opts.onPrivateLocked
  onReauthRequiredFn = opts.onReauthRequired ?? (() => {})
  onWorkspaceNotSelectedFn = opts.onWorkspaceNotSelected ?? (() => {})
  onNotesServiceDisabledFn = opts.onNotesServiceDisabled ?? (() => {})
}

export interface ShareNoteListQuery {
  notebook?: string
  tag?: string
  starred?: boolean
  q?: string
  sortBy?: string
  sortDir?: string
  offset?: number
  limit?: number
}

function shareNoteListParams(opts?: ShareNoteListQuery): string {
  const params = new URLSearchParams()
  if (opts?.notebook) params.set('notebook', opts.notebook)
  if (opts?.tag) params.set('tag', opts.tag)
  if (opts?.starred) params.set('starred', 'true')
  if (opts?.q) params.set('q', opts.q)
  if (opts?.sortBy) params.set('sortBy', opts.sortBy)
  if (opts?.sortDir) params.set('sortDir', opts.sortDir)
  if (opts?.offset !== undefined) params.set('offset', String(opts.offset))
  if (opts?.limit) params.set('limit', String(opts.limit))
  return params.toString()
}

/** 讓單機後端知道請求來自 App 殼層（匯入上限豁免）；瀏覽器不送，web 伺服器也不採信。 */
function importShellHeaders(): Record<string, string> {
  return isNative() ? { 'X-WebNote-Shell': 'native' } : {}
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  await ensureApiReady()
  const headers = new Headers(init.headers)
  if (!headers.has('Content-Type') && !(init.body instanceof FormData)) {
    headers.set('Content-Type', 'application/json')
  }

  const rawToken = getAuthTokenFn()?.trim()
  if (rawToken && rawToken !== 'null' && rawToken !== 'undefined') {
    headers.set('Authorization', `Bearer ${rawToken}`)
  }
  const pt = getPrivateTokenFn()
  if (pt) {
    headers.set('X-Private-Token', pt)
  }

  const resp = await fetch(apiUrl(path), {
    ...init,
    headers,
    credentials: 'include'
  })

  if (!resp.ok) {
    let errMsg = `HTTP ${resp.status}`
    let errCode: string | undefined
    let warnings: string[] | undefined
    let errData: Record<string, unknown> | undefined
    try {
      const body = (await resp.json()) as { error?: string; code?: string; warnings?: string[] }
      if (body.error) errMsg = body.error
      errCode = body.code
      warnings = body.warnings
      errData = body as Record<string, unknown>
    } catch {
      // ignore json parse error
    }

    if (resp.status === 401) {
      if (errCode === 'REAUTH_REQUIRED') {
        onReauthRequiredFn()
      } else if (errCode !== 'GIT_AUTH_FAILED') {
        // GIT_AUTH_FAILED 是「遠端 Git Token 無效」，屬於連線表單的錯誤，
        // 不可當成 WebNote 登入失效（否則會把頁面導走、看不到錯誤訊息）。
        onUnauthorizedFn()
      }
    } else if (resp.status === 403 && errCode === 'PRIVATE_LOCKED') {
      onPrivateLockedFn()
    } else if (resp.status === 403 && errCode === 'NOTES_SERVICE_DISABLED') {
      onNotesServiceDisabledFn()
    } else if (resp.status === 409 && errCode === 'WORKSPACE_NOT_SELECTED') {
      onWorkspaceNotSelectedFn()
    }
    throw new ApiError(errMsg, resp.status, errCode, warnings, errData)
  }

  return (await resp.json()) as T
}

export const webnoteApi = {
  getAuthProviders() {
    return request<AuthProvidersResponse>('/auth/providers')
  },

  checkAuth() {
    return request<AuthCheckResponse>('/auth/check')
  },

  login(payload: AuthLoginRequest) {
    return request<AuthLoginResponse>('/auth/login', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  logout() {
    return request<{ ok: boolean }>('/auth/logout', { method: 'POST' })
  },

  setupPrivatePin(pin: string, currentPin?: string) {
    return request<PrivateUnlockResponse>('/auth/private/setup', {
      method: 'POST',
      body: JSON.stringify({ pin, currentPin })
    })
  },

  unlockPrivateZone(pin: string) {
    return request<PrivateUnlockResponse>('/auth/private/unlock', {
      method: 'POST',
      body: JSON.stringify({ pin })
    })
  },

  // --- 本機 PAT 直連（桌面單機模式）---
  /** 以 Personal Access Token 直接連線遠端 Git 平台（不需 WebNote OAuth Server） */
  connectLocalGit(payload: LocalConnectPayload) {
    return request<LocalConnectionResponse>('/local/connect', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  getLocalConnection() {
    return request<LocalConnectionResponse>('/local/connection')
  },

  /** 目前生效的本機筆記庫資料夾（桌面單機模式可切換）。 */
  getVaultPath() {
    return request<LocalVaultInfo>('/vault/path')
  },

  /** 切換本機筆記庫資料夾（僅桌面單機模式；會重建索引）。 */
  setVaultPath(path: string) {
    return request<LocalVaultInfo>('/vault/path', {
      method: 'POST',
      body: JSON.stringify({ path })
    })
  },

  /** 啟動背景切換本機筆記庫任務（回 202 任務快照；進度走 SSE vault_switch_progress）。 */
  startVaultSwitch(path: string) {
    return request<VaultSwitchJob>('/vault/switch', {
      method: 'POST',
      body: JSON.stringify({ path })
    })
  },

  /** 查目前（或最後一次）切換任務；沒有則 active=false。 */
  getVaultSwitchStatus() {
    return request<{ active: boolean; job?: VaultSwitchJob }>('/vault/switch')
  },

  disconnectLocalGit() {
    return request<{ ok: boolean }>('/local/connection', { method: 'DELETE' })
  },

  // --- 一鍵 OAuth（向已設定的 git-note service 配對；client secret 只留在 service）---
  /** 產生配對碼並回傳 service 授權頁網址（前端以系統瀏覽器開啟）。 */
  startLocalServicePair() {
    return request<LocalServicePairStartResponse>('/local/pair/start', { method: 'POST' })
  },

  /** 輪詢配對結果；由本機 sidecar 代詢 service，取回 Token 後加密存成本機連線。 */
  pollLocalServicePair(code: string) {
    return request<LocalServicePairPollResponse>(`/local/pair/${encodeURIComponent(code)}`)
  },

  /** service 授權頁：把目前登入者的 Git 憑證放入桌面端的一次性配對碼。 */
  authorizeDesktopPair(code: string) {
    return request<DesktopPairAuthorizeResult>('/desktop/pair/authorize', {
      method: 'POST',
      body: JSON.stringify({ code })
    })
  },

  // --- 已登錄的遠端 Git 帳號（桌面多帳號）---
  listGitConnections() {
    return request<GitConnectionsResponse>('/git/connections')
  },

  activateGitConnection(id: string) {
    return request<{ ok: boolean; activeId?: string }>(
      `/git/connections/${encodeURIComponent(id)}/activate`,
      { method: 'POST' }
    )
  },

  revokeGitConnection(id: string) {
    return request<{ ok: boolean; activeId?: string }>(
      `/git/connections/${encodeURIComponent(id)}`,
      { method: 'DELETE' }
    )
  },

  // --- 多用戶 Git Workspace & 同步 ---
  /**
   * localOnly：僅本機已 Clone 清單（不打遠端，首屏加速）
   * metaOnly：本機清單只回 DB 元資料，不跑每庫 git status（Switcher／選庫頁首屏）
   */
  listWorkspaceRepos(opts?: { localOnly?: boolean; metaOnly?: boolean }) {
    const params = new URLSearchParams()
    if (opts?.localOnly) params.set('localOnly', '1')
    if (opts?.metaOnly) params.set('metaOnly', '1')
    const q = params.toString()
    return request<WorkspaceReposResponse>(`/workspace/repos${q ? `?${q}` : ''}`)
  },

  createWorkspaceRepo(payload: CreateRepoPayload) {
    return request<RemoteRepoInfo>('/workspace/repos', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  publishLocalNotebook(payload: CreateRepoPayload & { workspaceId?: string }) {
    return request<WorkspaceSummary>('/workspace/local-notebook/publish', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  /** 列出遠端儲存庫可選的分支（首次 Clone 前選分支；已有本機副本時不需要） */
  listWorkspaceBranches(repoFullName: string) {
    const q = new URLSearchParams({ repoFullName }).toString()
    return request<RepoBranchesResponse>(`/workspace/branches?${q}`)
  },

  /**
   * 選庫 / Clone：
   * - 本機可重用 → 200 + workspace（mode: ready），可立刻進工作台
   * - 首次 Clone → 202 + job（mode: accepted），進度由 SSE / 輪詢取得
   * branch 僅用於首次 Clone，選定後固定不可切換；已有本機副本時會被忽略。
   */
  async selectWorkspaceRepo(repoFullName: string, branch?: string): Promise<SelectWorkspaceResult> {
    await ensureApiReady()
    const headers = new Headers({ 'Content-Type': 'application/json' })
    const rawToken = getAuthTokenFn()?.trim()
    if (rawToken && rawToken !== 'null' && rawToken !== 'undefined') {
      headers.set('Authorization', `Bearer ${rawToken}`)
    }
    const pt = getPrivateTokenFn()
    if (pt) headers.set('X-Private-Token', pt)

    const payload: { repoFullName: string; branch?: string } = { repoFullName }
    if (branch) payload.branch = branch
    const resp = await fetch(apiUrl('/workspace/select'), {
      method: 'POST',
      headers,
      credentials: 'include',
      body: JSON.stringify(payload)
    })

    if (!resp.ok) {
      let errMsg = `HTTP ${resp.status}`
      let errCode: string | undefined
      let warnings: string[] | undefined
      let errData: Record<string, unknown> | undefined
      try {
        const body = (await resp.json()) as { error?: string; code?: string; warnings?: string[] }
        if (body.error) errMsg = body.error
        errCode = body.code
        warnings = body.warnings
        errData = body as Record<string, unknown>
      } catch {
        // ignore
      }
      if (resp.status === 401) {
        if (errCode === 'REAUTH_REQUIRED') onReauthRequiredFn()
        else onUnauthorizedFn()
      } else if (resp.status === 403 && errCode === 'PRIVATE_LOCKED') {
        onPrivateLockedFn()
      } else if (resp.status === 409 && errCode === 'WORKSPACE_NOT_SELECTED') {
        onWorkspaceNotSelectedFn()
      }
      throw new ApiError(errMsg, resp.status, errCode, warnings, errData)
    }

    const body = await resp.json()
    if (resp.status === 200) {
      return { mode: 'ready', workspace: body as WorkspaceSummary }
    }
    const accepted = body as { jobId: string; existing: boolean; job: CloneJobInfo }
    return {
      mode: 'accepted',
      jobId: accepted.jobId,
      existing: accepted.existing,
      job: accepted.job
    }
  },

  getCloneJobsState() {
    return request<CloneJobsStateResponse>('/workspace/clone-jobs/active')
  },

  getCloneJob(id: string) {
    return request<CloneJobInfo>(`/workspace/clone-jobs/${encodeURIComponent(id)}`)
  },

  getWorkspaceStatus() {
    return request<GitStatusResponse>('/workspace/status')
  },

  /** 單檔相對上次 commit 的對照（僅未提交有意義） */
  getWorkspaceDiff(path: string) {
    return request<GitFileDiffResponse>(`/workspace/diff?path=${encodeURIComponent(path)}`)
  },

  /** 捨棄一篇筆記的未提交變更（.md ＋ 該筆記附件目錄） */
  discardNoteChanges(path: string) {
    return request<GitStatusResponse>('/workspace/discard', {
      method: 'POST',
      body: JSON.stringify({ path })
    })
  },

  workspaceFetch() {
    return request<GitStatusResponse>('/workspace/fetch', { method: 'POST' })
  },

  workspacePull(autostash = false) {
    return request<GitPullResponse>('/workspace/pull', {
      method: 'POST',
      body: JSON.stringify({ autostash })
    })
  },

  workspaceCommit(message: string, confirmLargeFiles = false) {
    return request<GitCommitResponse>('/workspace/commit', {
      method: 'POST',
      body: JSON.stringify({ message, confirmLargeFiles })
    })
  },

  workspacePush() {
    return request<GitPushResponse>('/workspace/push', { method: 'POST' })
  },

  workspaceDisconnect() {
    return request<{ ok: boolean }>('/workspace/disconnect', { method: 'POST' })
  },

  /** 切回本機筆記庫（清掉目前啟用的 Git 工作區，保留連線與副本）。 */
  workspaceUseLocal() {
    return request<{ ok: boolean; workspace?: WorkspaceSummary }>('/workspace/local', { method: 'POST' })
  },

  /** 先把筆記存在本機：建立（或切回）預設的「本機筆記」副本。 */
  enableLocalNotebook() {
    return request<{ ok: boolean; workspace?: WorkspaceSummary }>('/workspace/local-notebook', {
      method: 'POST'
    })
  },

  /** 建立一條新的未連結本機副本（各自獨立資料夾與索引）並切換過去。 */
  createLocalWorkspace(name: string) {
    return request<{ ok: boolean; workspace?: WorkspaceSummary }>('/workspace/local-copy', {
      method: 'POST',
      body: JSON.stringify({ name })
    })
  },

  /** 切換到指定的本機副本（workspaceId 為空時切到預設本機筆記）。 */
  selectLocalWorkspace(workspaceId: string) {
    return request<{ ok: boolean; workspace?: WorkspaceSummary }>('/workspace/local-copy/select', {
      method: 'POST',
      body: JSON.stringify({ workspaceId })
    })
  },

  /** 刪除本機已 Clone 的工作副本；force=false 時若仍有未同步變更會回 409 WORKSPACE_DIRTY */
  workspaceRemoveLocal(repoFullName: string, force = false) {
    return request<{
      ok: boolean
      repoFullName: string
      freedBytes: number
      wasActive: boolean
    }>('/workspace/remove-local', {
      method: 'POST',
      body: JSON.stringify({ repoFullName, force })
    })
  },

  getSystemStatus() {
    return request<SystemStatusResponse>('/system/status')
  },

  rebuildIndex() {
    return request<{ indexed: number }>('/index/rebuild', { method: 'POST' })
  },

  listTrash(path = '.trash') {
    const params = new URLSearchParams({ path })
    return request<{ items: TrashItem[] }>(`/trash?${params.toString()}`)
  },

  emptyTrash() {
    return request<{ deleted: number; kept: number }>('/trash/empty', { method: 'POST' })
  },

  restoreTrash(id: string) {
    return request<RestoreTrashResult>('/trash/restore', {
      method: 'POST',
      body: JSON.stringify({ id })
    })
  },

  listNotebooks() {
    return request<{
      items: NotebookNode[]
      totalNotes: number
      starredCount: number
      privateUnlocked: boolean
    }>('/notebooks')
  },

  createNotebook(path: string) {
    return request<NotebookNode>('/notebooks', {
      method: 'POST',
      body: JSON.stringify({ path })
    })
  },

  renameNotebook(path: string, newName: string) {
    return request<NotebookNode>('/notebooks/rename', {
      method: 'POST',
      body: JSON.stringify({ path, newName })
    })
  },

  moveNotebook(path: string, targetParent: string) {
    return request<NotebookNode>('/notebooks/move', {
      method: 'POST',
      body: JSON.stringify({ path, targetParent })
    })
  },

  deleteNotebook(path: string) {
    const params = new URLSearchParams({ path })
    return request<{ deleted: boolean; path: string }>(`/notebooks?${params.toString()}`, {
      method: 'DELETE'
    })
  },

  listTags() {
    return request<{ items: TagStat[] }>('/tags')
  },

  listNotes(q: NoteListQuery, signal?: AbortSignal) {
    const params = new URLSearchParams()
    if (q.notebook) params.set('notebook', q.notebook)
    if (q.tag) params.set('tag', q.tag)
    if (q.starred) params.set('starred', 'true')
    if (q.q) params.set('q', q.q)
    if (q.sortBy) params.set('sortBy', q.sortBy)
    if (q.sortDir) params.set('sortDir', q.sortDir)
    if (q.includePrivate) params.set('includePrivate', 'true')
    if (q.offset !== undefined) params.set('offset', String(q.offset))
    if (q.limit !== undefined) params.set('limit', String(q.limit))
    return request<PaginatedNotes>(`/notes?${params.toString()}`, { signal })
  },

  getNote(notePath: string, signal?: AbortSignal) {
    const params = new URLSearchParams({ path: notePath })
    return request<NoteDetail>(`/notes/detail?${params.toString()}`, { signal })
  },

  createNote(payload: SaveNotePayload) {
    return request<NoteDetail>('/notes', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  updateNote(notePath: string, payload: SaveNotePayload) {
    const params = new URLSearchParams({ path: notePath })
    return request<NoteDetail>(`/notes?${params.toString()}`, {
      method: 'PUT',
      body: JSON.stringify(payload)
    })
  },

  moveNote(notePath: string, payload: MoveNotePayload) {
    const params = new URLSearchParams({ path: notePath })
    return request<NoteDetail>(`/notes/move?${params.toString()}`, {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  deleteNote(notePath: string) {
    const params = new URLSearchParams({ path: notePath })
    return request<{ deleted: boolean; path: string }>(`/notes?${params.toString()}`, {
      method: 'DELETE'
    })
  },

  search(
    query: string,
    includePrivate = true,
    scope?: { notebook?: string; tag?: string; starred?: boolean }
  ) {
    const params = new URLSearchParams({
      q: query,
      includePrivate: includePrivate ? 'true' : 'false'
    })
    if (scope?.notebook) params.set('notebook', scope.notebook)
    if (scope?.tag) params.set('tag', scope.tag)
    if (scope?.starred) params.set('starred', 'true')
    return request<{ items: SearchHit[]; hiddenPrivateCount: number }>(`/search?${params.toString()}`)
  },

  importRemoteImage(notePath: string, url: string) {
    const params = new URLSearchParams({ note: notePath })
    return request<AttachmentInfo>(`/assets/import-remote?${params.toString()}`, {
      method: 'POST',
      body: JSON.stringify({ url })
    })
  },

  uploadAsset(notePath: string, file: File) {
    const params = new URLSearchParams({ note: notePath })
    const fd = new FormData()
    fd.append('file', file)
    return request<AttachmentInfo>(`/assets/upload?${params.toString()}`, {
      method: 'POST',
      body: fd
    })
  },

  // --- 匯入外部筆記（.nsx／.enex）：分段上傳 → 轉換 ---
  /** 上限依管理員設定；只有桌面 App 連自己的單機後端時回 0（不限制）。 */
  getImportLimits() {
    return request<{ maxBytes: number; chunkSize: number }>('/import/limits', { headers: importShellHeaders() })
  },

  createImportUpload(fileName: string, size: number) {
    return request<ImportUploadSession>('/import/uploads', {
      method: 'POST',
      headers: importShellHeaders(),
      body: JSON.stringify({ fileName, size })
    })
  },

  /** 上傳一段原始位元組；回傳伺服器已收到的總量（重送重疊段落是安全的）。 */
  uploadImportChunk(uploadId: string, offset: number, chunk: Blob, signal?: AbortSignal) {
    return request<{ received: number; size: number }>(
      `/import/uploads/${encodeURIComponent(uploadId)}?offset=${offset}`,
      {
        method: 'PUT',
        headers: { 'Content-Type': 'application/octet-stream' },
        body: chunk,
        signal
      }
    )
  },

  cancelImportUpload(uploadId: string) {
    return request<{ ok: boolean }>(`/import/uploads/${encodeURIComponent(uploadId)}`, { method: 'DELETE' })
  },

  importNotes(payload: { uploadId: string; targetFolder?: string; skipTrash?: boolean }) {
    return request<ImportNotesReport>('/import/notes', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  getOfficeEditorConfig(notePath: string, assetRelPath: string, mode: 'edit' | 'view' = 'edit') {
    const params = new URLSearchParams({
      note: notePath,
      file: assetRelPath,
      mode
    })
    return request<OfficeEditorResponse>(`/office/config?${params.toString()}`)
  },

  /** 桌面版：列出本機可用來開啟該附件的程式（第一個固定為系統預設）。 */
  listOfficeOpeners(assetRelPath: string) {
    const params = new URLSearchParams({ file: assetRelPath })
    return request<{ openers: OfficeOpenerInfo[] }>(`/office/openers?${params.toString()}`)
  },

  /** 桌面版：用指定程式開啟附件；openerId 省略時交給系統預設關聯。 */
  openOfficeFile(notePath: string, assetRelPath: string, openerId = 'default') {
    return request<{ ok: boolean }>('/office/open', {
      method: 'POST',
      body: JSON.stringify({ note: notePath, file: assetRelPath, openerId })
    })
  },

  buildAssetUrl(
    notePath: string,
    assetRelPath: string,
    opts?: { download?: boolean; rawText?: boolean }
  ): string {
    const params = new URLSearchParams({
      note: notePath,
      file: assetRelPath
    })
    const tok = getAuthTokenFn()
    if (tok) params.set('token', tok)
    const pt = getPrivateTokenFn()
    if (pt) params.set('pt', pt)
    if (opts?.download) params.set('download', '1')
    if (opts?.rawText) params.set('rawText', '1')
    return apiUrl(`/assets?${params.toString()}`)
  },

  /** 列表縮圖（可見列 lazy 請求；必要時後端現場產生快取） */
  buildNoteThumbnailUrl(notePath: string): string {
    const params = new URLSearchParams({ path: notePath })
    const tok = getAuthTokenFn()
    if (tok) params.set('token', tok)
    const pt = getPrivateTokenFn()
    if (pt) params.set('pt', pt)
    return apiUrl(`/notes/thumbnail?${params.toString()}`)
  },

  // --- Admin 系統設置 ---
  getAdminSystemSettings() {
    return request<AdminSystemSettings>('/admin/system-settings')
  },

  updateAdminSystemSettings(payload: AdminSystemSettingsUpdatePayload) {
    return request<AdminSystemSettings>('/admin/system-settings', {
      method: 'PUT',
      body: JSON.stringify(payload)
    })
  },

  // --- Admin OAuth Provider 設定 ---
  listAdminProviders() {
    return request<AdminOAuthProviderListResponse>('/admin/providers')
  },

  getAdminProvider(id: string) {
    return request<AdminOAuthProvider>(`/admin/providers/${encodeURIComponent(id)}`)
  },

  createAdminProvider(payload: AdminOAuthProviderUpsertPayload) {
    return request<AdminOAuthProvider>('/admin/providers', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  updateAdminProvider(id: string, payload: AdminOAuthProviderUpsertPayload) {
    return request<AdminOAuthProvider>(`/admin/providers/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(payload)
    })
  },

  patchAdminProvider(id: string, payload: AdminOAuthProviderPatchPayload) {
    return request<AdminOAuthProvider>(`/admin/providers/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(payload)
    })
  },

  deleteAdminProvider(id: string) {
    return request<{ ok: boolean }>(`/admin/providers/${encodeURIComponent(id)}`, {
      method: 'DELETE'
    })
  },

  // --- 分享 ---
  createShare(payload: CreateSharePayload) {
    return request<ShareInfo>('/shares', { method: 'POST', body: JSON.stringify(payload) })
  },

  listOwnedShares() {
    return request<ShareListResponse>('/shares')
  },

  listReceivedShares() {
    return request<ShareListResponse>('/shares/received')
  },

  revokeShare(id: string) {
    return request<{ ok: boolean }>(`/shares/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** 重新產生公開連結（明文只回傳一次；僅 public 分享有效） */
  regenerateShareToken(id: string) {
    return request<ShareInfo>(`/shares/${encodeURIComponent(id)}/regenerate-token`, {
      method: 'POST'
    })
  },

  listShareGroups() {
    return request<{ items: ShareGroupInfo[] }>('/share-groups')
  },

  listShareUsers(q?: string) {
    const qs = q ? `?q=${encodeURIComponent(q)}` : ''
    return request<{ items: KnownUserInfo[] }>(`/share-users${qs}`)
  },

  getSharedMeta(id: string) {
    return request<ShareInfo>(`/shared/${encodeURIComponent(id)}`)
  },

  listSharedNotes(id: string, opts?: ShareNoteListQuery, signal?: AbortSignal) {
    const q = shareNoteListParams(opts)
    return request<PaginatedNotes>(`/shared/${encodeURIComponent(id)}/notes${q ? `?${q}` : ''}`, { signal })
  },

  getSharedNote(id: string, path: string, signal?: AbortSignal) {
    return request<NoteDetail>(
      `/shared/${encodeURIComponent(id)}/notes/detail?path=${encodeURIComponent(path)}`,
      { signal }
    )
  },

  listSharedNotebooks(id: string) {
    return request<{ items: NotebookNode[]; totalNotes: number; starredCount: number }>(
      `/shared/${encodeURIComponent(id)}/notebooks`
    )
  },

  listSharedTags(id: string) {
    return request<{ items: TagStat[] }>(`/shared/${encodeURIComponent(id)}/tags`)
  },

  /** 在「此分享允許的範圍內」全文檢索（範圍限制由後端套用） */
  searchShared(id: string, query: string, signal?: AbortSignal) {
    const params = new URLSearchParams({ q: query })
    return request<{ items: SearchHit[]; hiddenPrivateCount: number }>(
      `/shared/${encodeURIComponent(id)}/search?${params.toString()}`,
      { signal }
    )
  },

  buildSharedAssetUrl(
    shareId: string,
    notePath: string,
    assetRelPath: string,
    opts?: { download?: boolean; rawText?: boolean }
  ) {
    const params = new URLSearchParams({ note: notePath, file: assetRelPath })
    if (opts?.download) params.set('download', '1')
    if (opts?.rawText) params.set('rawText', '1')
    return apiUrl(`/shared/${encodeURIComponent(shareId)}/assets?${params.toString()}`)
  },

  buildSharedNoteThumbnailUrl(shareId: string, notePath: string) {
    const params = new URLSearchParams({ path: notePath })
    return apiUrl(`/shared/${encodeURIComponent(shareId)}/notes/thumbnail?${params.toString()}`)
  },

  getSharedOfficeConfig(shareId: string, note: string, file: string) {
    const params = new URLSearchParams({ note, file })
    return request<OfficeEditorResponse>(
      `/shared/${encodeURIComponent(shareId)}/office/config?${params.toString()}`
    )
  },

  getPublicShareMeta(token: string) {
    return request<ShareInfo>(`/public/shares/${encodeURIComponent(token)}`)
  },

  listPublicShareNotes(token: string, opts?: ShareNoteListQuery, signal?: AbortSignal) {
    const q = shareNoteListParams(opts)
    return request<PaginatedNotes>(
      `/public/shares/${encodeURIComponent(token)}/notes${q ? `?${q}` : ''}`,
      { signal }
    )
  },

  getPublicShareNote(token: string, path: string, signal?: AbortSignal) {
    return request<NoteDetail>(
      `/public/shares/${encodeURIComponent(token)}/notes/detail?path=${encodeURIComponent(path)}`,
      { signal }
    )
  },

  listPublicShareNotebooks(token: string) {
    return request<{ items: NotebookNode[]; totalNotes: number; starredCount: number }>(
      `/public/shares/${encodeURIComponent(token)}/notebooks`
    )
  },

  listPublicShareTags(token: string) {
    return request<{ items: TagStat[] }>(`/public/shares/${encodeURIComponent(token)}/tags`)
  },

  /** 公開分享的範圍內全文檢索（後端有 token 限流） */
  searchPublicShare(token: string, query: string, signal?: AbortSignal) {
    const params = new URLSearchParams({ q: query })
    return request<{ items: SearchHit[]; hiddenPrivateCount: number }>(
      `/public/shares/${encodeURIComponent(token)}/search?${params.toString()}`,
      { signal }
    )
  },

  buildPublicShareAssetUrl(
    token: string,
    notePath: string,
    assetRelPath: string,
    opts?: { download?: boolean; rawText?: boolean }
  ) {
    const params = new URLSearchParams({ note: notePath, file: assetRelPath })
    if (opts?.download) params.set('download', '1')
    if (opts?.rawText) params.set('rawText', '1')
    return apiUrl(`/public/shares/${encodeURIComponent(token)}/assets?${params.toString()}`)
  },

  buildPublicShareNoteThumbnailUrl(token: string, notePath: string) {
    const params = new URLSearchParams({ path: notePath })
    return apiUrl(`/public/shares/${encodeURIComponent(token)}/notes/thumbnail?${params.toString()}`)
  },

  getPublicShareOfficeConfig(token: string, note: string, file: string) {
    const params = new URLSearchParams({ note, file })
    return request<OfficeEditorResponse>(
      `/public/shares/${encodeURIComponent(token)}/office/config?${params.toString()}`
    )
  },

  // --- Admin 群組 ---
  listAdminGroups() {
    return request<{ items: ShareGroupInfo[] }>('/admin/groups')
  },

  createAdminGroup(payload: { name: string; description?: string }) {
    return request<ShareGroupInfo>('/admin/groups', {
      method: 'POST',
      body: JSON.stringify(payload)
    })
  },

  updateAdminGroup(id: string, payload: { name: string; description?: string }) {
    return request<ShareGroupInfo>(`/admin/groups/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(payload)
    })
  },

  deleteAdminGroup(id: string) {
    return request<{ ok: boolean }>(`/admin/groups/${encodeURIComponent(id)}`, {
      method: 'DELETE'
    })
  },

  listAdminGroupMembers(id: string) {
    return request<{ items: ShareGroupMemberInfo[] }>(
      `/admin/groups/${encodeURIComponent(id)}/members`
    )
  },

  addAdminGroupMember(id: string, payload: { userId?: string; login?: string }) {
    return request<{ ok: boolean; userId: string }>(
      `/admin/groups/${encodeURIComponent(id)}/members`,
      { method: 'POST', body: JSON.stringify(payload) }
    )
  },

  removeAdminGroupMember(groupId: string, userId: string) {
    return request<{ ok: boolean }>(
      `/admin/groups/${encodeURIComponent(groupId)}/members/${encodeURIComponent(userId)}`,
      { method: 'DELETE' }
    )
  },

  listAdminUsers(q?: string) {
    const qs = q ? `?q=${encodeURIComponent(q)}` : ''
    return request<{ items: KnownUserInfo[] }>(`/admin/users${qs}`)
  },

  connectEvents(onEvent: (msg: SSEMessage) => void): () => void {
    const params = new URLSearchParams()
    const tok = getAuthTokenFn()
    if (tok) params.set('token', tok)

    let es: EventSource | null = null
    let disposed = false
    let retryTimer: ReturnType<typeof setTimeout> | null = null
    let attempt = 0

    const clearRetry = () => {
      if (retryTimer) {
        clearTimeout(retryTimer)
        retryTimer = null
      }
    }

    const attach = (socket: EventSource) => {
      socket.onmessage = (ev) => {
        try {
          const parsed = JSON.parse(ev.data) as SSEMessage
          onEvent(parsed)
        } catch {
          // ignore malformed frame
        }
      }
      socket.onopen = () => {
        attempt = 0
      }
      // 背景暫停／本機後端重啟後 EventSource 會斷；指數退避重連（M3）。
      socket.onerror = () => {
        socket.close()
        if (es === socket) es = null
        if (disposed) return
        const delayMs = Math.min(30_000, 1000 * 2 ** Math.min(attempt, 5))
        attempt += 1
        clearRetry()
        retryTimer = setTimeout(() => {
          void open()
        }, delayMs)
      }
    }

    const open = async () => {
      if (disposed) return
      clearRetry()
      try {
        await ensureApiReady()
      } catch {
        // 位址尚未就緒：稍後再試，勿放棄整條事件流。
        if (disposed) return
        retryTimer = setTimeout(() => {
          void open()
        }, 1500)
        return
      }
      if (disposed) return
      es?.close()
      es = new EventSource(apiUrl(`/events?${params.toString()}`), {
        withCredentials: true
      })
      attach(es)
    }

    void open()

    const onResume = () => {
      if (disposed || document.visibilityState === 'hidden') return
      attempt = 0
      void open()
    }
    document.addEventListener('visibilitychange', onResume)
    window.addEventListener('webnote:backend-resumed', onResume)

    return () => {
      disposed = true
      clearRetry()
      document.removeEventListener('visibilitychange', onResume)
      window.removeEventListener('webnote:backend-resumed', onResume)
      es?.close()
      es = null
    }
  }
}
