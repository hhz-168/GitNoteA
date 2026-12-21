export interface NoteSummary {
  /** Vault 內相對路徑（使用正斜線，例如 "保險/我的保險.md"） */
  path: string
  /** 筆記標題（優先 YAML title → 正文第一個 ATX 標題 → 檔名） */
  title: string
  /** 所屬筆記本路徑（例如 "保險" 或 "_private/家 password"） */
  notebook: string
  /** 標籤陣列 */
  tags: string[]
  /** 是否加星（frontmatter starred: true） */
  starred: boolean
  /** 建立時間字串 (YYYY-MM-DD HH:mm) */
  created: string
  /** 修改時間字串 (YYYY-MM-DD HH:mm) */
  modified: string
  /** 純文字摘要（供中間欄卡片顯示） */
  excerpt: string
  /** 供卡片顯示的第一張縮圖相對路徑（例如 "attachments/xxx.png"） */
  thumbnailAsset?: string
  /** 縮圖快取狀態：pending（待產）｜ready（已有快取）｜none（無圖） */
  thumbStatus?: 'pending' | 'ready' | 'none'
  /** 是否含有附件 */
  hasAttachments: boolean
  /** 是否位於 _private 私密保護區 */
  isPrivate: boolean
  /** 檔案內容雜湊（防覆蓋衝突用 ETag） */
  etag: string
}

export interface TrashItem {
  /** 去掉刪除時間前綴後的顯示名稱 */
  name: string
  /** Vault 內路徑，例如 ".trash/123_標題.md" */
  path: string
  /** folder | note | image | pdf | file */
  kind: 'folder' | 'note' | 'image' | 'pdf' | 'file'
  size: number
  modifiedAt: string
  /** .trash 第一層的項目名稱；可還原的項目才有 */
  id?: string
  /** 刪除前的位置 */
  originalPath?: string
  restorable: boolean
}

export interface RestoreTrashResult {
  kind: 'note' | 'notebook'
  path: string
}

export interface AttachmentInfo {
  /** 檔名（例如 "全球人壽-皮業績.pdf"） */
  name: string
  /** 相對於筆記所在目錄的路徑（例如 "attachments/全球人壽-皮業績.pdf"） */
  relPath: string
  /** 檔案大小（Bytes） */
  size: number
  /** MIME 類型或分類：image | pdf | code | office | other */
  kind: 'image' | 'pdf' | 'code' | 'office' | 'other'
  /** 修改時間 ISO 字串 */
  modifiedAt: string
}

/** ONLYOFFICE 編輯器設定回應（config 已由後端簽章） */
export interface OfficeEditorResponse {
  documentServerUrl: string
  config: Record<string, unknown>
  canEdit: boolean
  fileType: string
}

/**
 * 本機可用來開啟 Office 附件的程式（桌面版）。
 * `default` 代表交給作業系統的檔案關聯決定，因此永遠排在清單第一個。
 */
export interface OfficeOpenerInfo {
  id: string
  name: string
  /** default：系統預設關聯；app：桌面軟體；browser：瀏覽器；chooser：系統原生「開啟方式」對話框 */
  kind: 'default' | 'app' | 'browser' | 'chooser'
  /** 支援的副檔名（不含點）；未提供表示不限制 */
  extensions?: string[]
  /** 補充說明（例如尚未設定預設程式） */
  hint?: string
}

export interface NoteDetail extends NoteSummary {
  /** 不含 YAML Frontmatter 的純 Markdown 內文 */
  content: string
  /** 完整原始檔案內容（含 Frontmatter，供進階檢視或除錯） */
  rawContent?: string
  /** 額外保留的自訂 Frontmatter 欄位 */
  extraMeta?: Record<string, unknown>
  /** 此筆記關聯或所在目錄偵測到的附件清單 */
  attachments: AttachmentInfo[]
}

export interface SaveNotePayload {
  path?: string
  notebook?: string
  title: string
  tags: string[]
  starred?: boolean
  content: string
  /** 若提供則檢查是否與磁碟最新版本一致 */
  expectedEtag?: string
}

export interface MoveNotePayload {
  targetNotebook: string
  newTitle?: string
}

export interface NotebookNode {
  /** 筆記本路徑 ID（例如 "電腦設計" 或 "_private/家 password"） */
  path: string
  /** 顯示名稱（例如 "家 password"） */
  name: string
  /** 此目錄直屬筆記數 */
  noteCount: number
  /** 包含子目錄的總筆記數 */
  totalCount: number
  /** 是否屬於 _private 私密區 */
  isPrivate: boolean
  /** 子筆記本節點 */
  children: NotebookNode[]
}

export interface TagStat {
  name: string
  count: number
}

export interface SearchHit {
  path: string
  title: string
  notebook: string
  tags: string[]
  modified: string
  /** SQLite FTS5 回傳含 <mark> 標記之片段 */
  snippet: string
  isPrivate: boolean
  /** 內文中關鍵字出現的總次數（後端計算；舊版後端可能沒有此欄位） */
  matchCount?: number
}

export interface NoteListQuery {
  notebook?: string
  tag?: string
  /** 只列出加星筆記 */
  starred?: boolean
  q?: string
  sortBy?: 'modified' | 'created' | 'title'
  sortDir?: 'asc' | 'desc'
  includePrivate?: boolean
  offset?: number
  limit?: number
}

export interface PaginatedNotes {
  items: NoteSummary[]
  total: number
  offset: number
  limit: number
}

export interface AuthLoginRequest {
  username: string
  password: string
}

export interface AuthLoginResponse {
  token: string
  username: string
  expiresAt: string
  authEnabled: boolean
  mode?: string
}

export interface PrivateUnlockRequest {
  pin: string
}

export interface PrivateSetupRequest {
  pin: string
  currentPin?: string
}

export interface PrivateUnlockResponse {
  privateToken: string
  expiresAt: string
  ttlMinutes: number
}

export interface SystemStatusResponse {
  authEnabled: boolean
  privateZoneEnabled: boolean
  vaultName: string
  totalNotes: number
  lastIndexedAt: string
  mode?: string
  /** 索引／WAL 異常時的提示文字（例如建議重建搜尋索引） */
  indexWarning?: string
}

/** 切換本機筆記庫的背景任務快照（SSE vault_switch_progress / GET /vault/switch）。 */
export type VaultSwitchStage = 'switching_local' | 'moving' | 'indexing' | 'done' | 'failed'

export interface VaultSwitchJob {
  id: string
  status: VaultSwitchStage
  percent: number
  detail: string
  done: number
  total: number
  target: string
  error?: string
}

export type SSEEventType =
  | 'note_updated'
  | 'note_deleted'
  | 'index_rebuilt'
  | 'clone_progress'
  | 'clone_done'
  | 'clone_failed'
  | 'vault_move_progress'
  | 'vault_move_done'
  | 'vault_switch_progress'
  | 'heartbeat'

export interface SSEMessage {
  type: SSEEventType
  path?: string
  timestamp: string
  /** clone_progress / clone_done / clone_failed 時為 CloneJobInfo */
  data?: unknown
}

// --- 多用戶 OAuth 與 Git 同步 DTO ---

export interface OAuthProviderInfo {
  id: string
  type: 'github' | 'gitlab' | 'gitea' | string
  name: string
}

export interface AuthProvidersResponse {
  authEnabled: boolean
  passwordLoginEnabled: boolean
  gitAvailable: boolean
  /** web 部署是否開放筆記服務；false 時此站僅提供授權服務 */
  noteServiceEnabled?: boolean
  providers: OAuthProviderInfo[]
}

export type RepoVisibility = 'public' | 'internal' | 'private'

export interface WorkspaceSummary {
  id?: string
  repoFullName: string
  branch: string
  isPrivate: boolean
  /** 可見性；後端尚未確認時省略（isPrivate=false 代表「公開或組織內部」） */
  visibility?: RepoVisibility
  reused?: boolean
  status?: GitStatusResponse
  previousStatus?: GitStatusResponse
  /** 遠端 Git 帳號資訊（同步頁顯示） */
  connectionId?: string
  providerType?: string
  providerName?: string
  remoteLogin?: string
  remoteBaseUrl?: string
  /** 遠端授權是否仍有效（false＝Token 已撤銷，無法同步） */
  remoteLinked?: boolean
  /** 該遠端帳號是否為目前啟用帳號 */
  accountActive?: boolean
  /** true＝尚未連結 Git 遠端、只存在本機的筆記庫 */
  localOnly?: boolean
}

export interface ClonedWorkspaceInfo {
  id: string
  repoFullName: string
  branch: string
  isPrivate: boolean
  visibility?: RepoVisibility
  isActive: boolean
  dirty: boolean
  dirtyCount: number
  ahead: number
  behind: number
  hasUnsyncedChanges: boolean
  updatedAt?: string
  /** 筆記副本在磁碟上的目錄（桌面版「打開檔位置」使用） */
  localPath?: string
  /** false = 目前未與遠端 Git 服務連結（已中斷授權／連線已刪除），仍可開啟本機筆記 */
  remoteLinked?: boolean
  /** 遠端 Git 帳號資訊 */
  connectionId?: string
  providerType?: string
  providerName?: string
  remoteLogin?: string
  remoteBaseUrl?: string
  /** 該遠端帳號是否為目前啟用帳號 */
  accountActive?: boolean
  /** true＝這份副本只存在本機，尚未連結 Git 遠端 */
  localOnly?: boolean
  /** true＝預設本機筆記（位於筆記庫根目錄），不可直接刪除 */
  isDefaultLocal?: boolean
}

export interface AuthCheckResponse {
  authenticated: boolean
  authEnabled: boolean
  mode: 'local' | 'oauth' | string
  userId?: string
  username?: string
  login?: string
  avatar?: string
  provider?: OAuthProviderInfo
  hasWorkspace: boolean
  workspace?: WorkspaceSummary
  privateZoneEnabled: boolean
  privatePinConfigured: boolean
  privateUnlocked: boolean
  gitAvailable: boolean
  isAdmin?: boolean
  /** 桌面版首次啟動尚未選過本機筆記庫（前端先導到選庫頁） */
  vaultSetupRequired?: boolean
  /** 桌面單機模式的固定 OAuth 回呼服務位址（如 http://127.0.0.1:53682）；空字串＝回呼服務未啟動 */
  localOAuthBase?: string
  /** 桌面單機模式是否已有可用的 Git 連線（PAT 或單機 OAuth） */
  localConnected?: boolean
  /** 使用者已選擇先把筆記存在本機，尚未連結 Git 也可以使用 */
  localNotebook?: boolean
  /** 桌面單機模式設定的 git-note service 網址；空字串＝未設定 */
  serviceUrl?: string
  /** 未自訂時使用的預設授權服務網址（官方預設或環境變數覆寫） */
  defaultServiceUrl?: string
  /** 桌面單機模式是否已啟用 git-note service（需同時有網址） */
  serviceEnabled?: boolean
  /** 系統政策是否允許 public / internal 儲存庫；false 時僅能選擇私人儲存庫 */
  allowPublicRepos?: boolean
  /** web 部署是否開放筆記服務；false 時此站僅提供授權服務 */
  noteServiceEnabled?: boolean
  /** 目前 Git 連線的平台網址（例如 https://github.com） */
  remoteBaseUrl?: string
}

export interface AdminAllowRule {
  any: boolean
  users?: string[]
}

export interface AdminOAuthProvider {
  id: string
  type: string
  name: string
  baseUrl: string
  internalUrl?: string
  clientId: string
  hasClientSecret: boolean
  caFile?: string
  scopes?: string
  allow: AdminAllowRule
  enabled: boolean
  callbackUrl?: string
  createdAt?: string
  updatedAt?: string
}

export interface AdminOAuthProviderUpsertPayload {
  id?: string
  type: string
  name?: string
  baseUrl?: string
  internalUrl?: string
  clientId: string
  /** 留空表示編輯時保留原密鑰 */
  clientSecret?: string
  caFile?: string
  scopes?: string
  allow: AdminAllowRule
  enabled?: boolean
}

export interface AdminOAuthProviderPatchPayload {
  enabled?: boolean
  allow?: AdminAllowRule
}

export interface AdminOAuthProviderListResponse {
  items: AdminOAuthProvider[]
  /** auth.public_base_url；供表單預覽 Callback URL */
  publicBaseUrl?: string
}

export interface AdminSystemSettings {
  adminUsername: string
  usingDefaultCredentials: boolean
  publicBaseUrl: string
  /** 桌面單機模式：git-note service 網址 */
  serviceUrl: string
  /** 桌面單機模式：未自訂時使用的預設授權服務網址 */
  defaultServiceUrl?: string
  /** 桌面單機模式：git-note service 是否啟用 */
  serviceEnabled: boolean
  /** web 部署：匯入外部筆記（.nsx／.enex）單檔上限（MB） */
  importMaxMb: number
  /** web 部署是否開放筆記服務；false 時僅提供授權服務 */
  noteServiceEnabled: boolean
}

export interface AdminSystemSettingsUpdatePayload {
  adminUsername?: string
  /** 空字串或不送＝不改密碼；首次自訂時必填 */
  adminPassword?: string
  publicBaseUrl?: string
  serviceUrl?: string
  serviceEnabled?: boolean
  importMaxMb?: number
  /** 關閉後此站僅提供授權服務（不開放非管理員登入，保留既有資料） */
  noteServiceEnabled?: boolean
}

// --- 本機 PAT 直連（桌面單機模式）DTO ---

/** 本機直連成功後的遠端帳號資訊（不含 Token） */
export interface LocalConnectAccount {
  login: string
  displayName?: string
  email?: string
  avatar?: string
  providerType: 'github' | 'gitlab' | 'gitea' | string
  baseUrl?: string
  provider: OAuthProviderInfo
}

export interface LocalConnectPayload {
  provider: 'github' | 'gitlab' | 'gitea'
  baseUrl: string
  token: string
}

export interface LocalConnectionResponse {
  connected: boolean
  account?: LocalConnectAccount
  repos?: RemoteRepoInfo[]
  warning?: string
}

// --- 本機向 git-note service 啟動一鍵 OAuth 配對（桌面／行動單機模式）---

export interface LocalServicePairStartResponse {
  code: string
  /** 以系統瀏覽器開啟的 service 授權頁網址（{serviceUrl}/desktop/pair#code=…） */
  pairUrl: string
  expiresInSeconds: number
}

export interface LocalServicePairPollResponse {
  status: 'pending' | 'ready' | 'expired' | 'error'
  account?: LocalConnectAccount
  error?: string
  code?: string
}

// --- 已登錄的遠端 Git 帳號（桌面多帳號切換）---

export interface GitConnectionInfo {
  id: string
  providerId: string
  providerType: string
  providerName: string
  baseUrl?: string
  login: string
  displayName?: string
  avatar?: string
  isActive: boolean
  updatedAt?: string
}

export interface GitConnectionsResponse {
  items: GitConnectionInfo[]
}

// --- 桌面端向 service 配對取得憑證 ---

export interface DesktopPairAccount {
  login: string
  displayName?: string
  email?: string
  avatar?: string
  providerType: 'github' | 'gitlab' | 'gitea' | string
  baseUrl?: string
}

export interface DesktopPairAuthorizeResult {
  ok: boolean
  account?: DesktopPairAccount
}

export interface DesktopPairPollResult {
  status: 'ready' | 'pending' | 'invalid'
  token?: string
  provider?: { id?: string; type: string; baseUrl?: string }
  account?: DesktopPairAccount
}

export interface RemoteRepoInfo {
  id: string
  fullName: string
  name: string
  private: boolean
  /** 儲存庫可見性；internal 為組織內部（所有已登入用戶可見），不等同 private */
  visibility?: RepoVisibility
  /** 非空代表依系統政策不可選擇 / Clone / 連結（allow_public_repos=false 時的 public / internal） */
  blockedReason?: string
  /** 非空代表允許使用但需提示風險（allow_public_repos=true 時的 public / internal） */
  visibilityWarning?: string
  defaultBranch: string
  sizeKb: number
  updatedAt?: string
  description?: string
  clonedLocally?: boolean
  isActive?: boolean
  dirtyCount?: number
  ahead?: number
  behind?: number
  hasUnsyncedChanges?: boolean
}

/** 遠端儲存庫的一個分支選項 */
export interface RepoBranchInfo {
  name: string
  isDefault?: boolean
}

/** GET /workspace/branches 的回應（首次 clone 前選分支） */
export interface RepoBranchesResponse {
  defaultBranch: string
  items: RepoBranchInfo[]
}

export interface WorkspaceReposResponse {
  items: RemoteRepoInfo[]
  clonedWorkspaces: ClonedWorkspaceInfo[]
  currentWorkspace?: WorkspaceSummary
  currentStatus?: GitStatusResponse
  /** 目前進行中的 clone / 切換任務（頁面刷新後據此接續顯示進度） */
  activeCloneJob?: CloneJobInfo
  /** 遠端清單無法取得時的提示（本機已 Clone 清單仍會回傳） */
  remoteError?: string
}

/** 桌面單機模式目前使用的本機筆記庫資料夾。 */
export interface LocalVaultInfo {
  path: string
  name: string
  /** 是否允許從 UI 更換資料夾（僅桌面單機模式） */
  editable: boolean
  /** 目前已切換到 Git 筆記庫，需先切回本機才能更換 */
  gitWorkspaceActive: boolean
  /** 設定是否已寫入資料庫（僅 POST 回應） */
  persisted?: boolean
  /** Git 筆記副本的根目錄（單機模式下為 <本機筆記庫>/repos） */
  reposPath?: string
}

// --- clone 背景任務 ---

export type CloneJobStatus = 'preparing' | 'cloning' | 'switching' | 'done' | 'failed'

export interface CloneJobInfo {
  id: string
  repoFullName: string
  /** 本次 clone 指定的分支；空值代表遠端預設分支 */
  branch?: string
  status: CloneJobStatus
  percent: number
  detail?: string
  error?: string
  errorCode?: string
  startedAt: string
  finishedAt?: string
  workspace?: WorkspaceSummary
}

export interface CloneJobsStateResponse {
  active: CloneJobInfo | null
  last: CloneJobInfo | null
}

/** POST /workspace/select 的 202 回應（首次 Clone / 進行中任務接續） */
export interface StartCloneJobResponse {
  jobId: string
  existing: boolean
  job: CloneJobInfo
}

/**
 * POST /workspace/select 結果：
 * - ready：本機可重用副本，後端同步 200 + WorkspaceSummary，可立刻進工作台
 * - accepted：首次 Clone，後端 202 + 背景任務，需顯示進度
 */
export type SelectWorkspaceResult =
  | { mode: 'ready'; workspace: WorkspaceSummary }
  | { mode: 'accepted'; jobId: string; existing: boolean; job: CloneJobInfo }

// --- 匯入外部筆記（Synology Note .nsx／Evernote .enex） ---

export type ImportFormat = 'nsx' | 'enex'

export interface ImportUploadSession {
  uploadId: string
  format: ImportFormat
  /** 每段上傳大小（位元組），目前固定 512KB */
  chunkSize: number
  /** 單檔上限；0＝不限制（桌面版） */
  maxBytes: number
}

export interface ImportNotesReport {
  format: ImportFormat
  notebooks: number
  notesFound: number
  notesConverted: number
  notesMissing: number
  notesOrphaned: number
  notesInTrash: number
  notesEncrypted: number
  todos: number
  attachmentsReferenced: number
  attachmentsCopied: number
  attachmentsMissing: number
  attachmentsOrphaned: number
  attachmentBytes: number
  unresolvedInternalLinks: number
  warnings?: Array<{ kind: string; note?: string; message: string }>
  indexed: number
}

export interface CreateRepoPayload {
  name: string
  description?: string
}

export interface GitChangedFile {
  path: string
  status: 'modified' | 'added' | 'deleted' | 'renamed' | 'untracked' | string
}

export interface GitLargeFile {
  path: string
  sizeBytes: number
}

export interface GitStatusResponse {
  repoFullName: string
  branch: string
  isPrivate: boolean
  hasUpstream: boolean
  ahead: number
  behind: number
  dirty: boolean
  changedFiles: GitChangedFile[]
  largeFiles: GitLargeFile[]
  hasGitIgnore: boolean
  privateNotice?: string
  /** 僅 /workspace/discard 回傳：被還原的搬移筆記回到的原始（HEAD）路徑 */
  restoredPath?: string
  /** 僅 /workspace/discard 回傳：指定的筆記路徑在還原後已不存在（被刪除） */
  removedPath?: string
}

/** 單檔相對 HEAD 的對照（全文；前端自行排版） */
export interface GitFileDiffResponse {
  path: string
  status: 'modified' | 'added' | 'deleted' | 'untracked' | 'renamed' | 'clean' | string
  oldText: string
  newText: string
  binary: boolean
}

export interface GitConflictCopy {
  originalPath: string
  conflictPath: string
}

export interface GitPullResponse {
  upToDate: boolean
  strategy: 'none' | 'fast-forward' | 'merge' | string
  updated: string[]
  conflicts: GitConflictCopy[]
  status: GitStatusResponse
}

export interface GitCommitResponse {
  commitSha: string
  warnings?: string[]
  status: GitStatusResponse
}

export interface GitPushResponse {
  status: GitStatusResponse
}

/**
 * 將筆記內的相對路徑附件轉換為後端串流預覽 URL
 */
export function buildAssetApiUrl(
  notePath: string,
  assetRelPath: string,
  apiBase = '/api/v1',
  privateToken?: string | null
): string {
  const params = new URLSearchParams({
    note: notePath,
    file: assetRelPath
  })
  if (privateToken) {
    params.set('pt', privateToken)
  }
  return `${apiBase}/assets?${params.toString()}`
}

/**
 * 從後端串流預覽 URL 還原回原始 Markdown 相對路徑（確保寫回 .md 零汙染）
 */
export function extractAssetRelPathFromUrl(url: string): string | null {
  try {
    if (!url.includes('/assets?')) return null
    const qIndex = url.indexOf('?')
    if (qIndex === -1) return null
    const params = new URLSearchParams(url.slice(qIndex + 1))
    const file = params.get('file')
    return file ? file : null
  } catch {
    return null
  }
}

/**
 * 依副檔名判斷附件分類
 */
export function classifyAttachmentKind(
  filename: string
): AttachmentInfo['kind'] {
  const ext = filename.split('.').pop()?.toLowerCase() ?? ''
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg', 'bmp', 'ico'].includes(ext)) {
    return 'image'
  }
  if (ext === 'pdf') {
    return 'pdf'
  }
  if (['docx', 'doc', 'xlsx', 'xls', 'pptx', 'ppt'].includes(ext)) {
    return 'office'
  }
  if (
    [
      'cs',
      'go',
      'ts',
      'js',
      'vue',
      'py',
      'sh',
      'bat',
      'ps1',
      'java',
      'xml',
      'json',
      'yaml',
      'yml',
      'sql',
      'c',
      'cpp',
      'h',
      'lua',
      'dts',
      'rul',
      'md',
      'txt',
      'ini',
      'conf'
    ].includes(ext)
  ) {
    return 'code'
  }
  return 'other'
}

/** 分享 ACL */
export type ShareAccess = 'public' | 'users' | 'groups'
export type ShareTargetType = 'note' | 'notebook'

export interface CreateSharePayload {
  targetType: ShareTargetType
  targetPath: string
  access: ShareAccess
  userIds?: string[]
  logins?: string[]
  groupIds?: string[]
}

export interface ShareInfo {
  id: string
  ownerUserId: string
  workspaceId: string
  targetType: ShareTargetType
  targetPath: string
  access: ShareAccess
  revoked: boolean
  createdAt: string
  updatedAt: string
  hasToken?: boolean
  userIds?: string[]
  logins?: string[]
  groupIds?: string[]
  /** 僅建立公開分享時回傳一次 */
  token?: string
  publicUrl?: string
}

export interface ShareListResponse {
  items: ShareInfo[]
  crossUserSharingEnabled: boolean
}

export interface ShareGroupInfo {
  id: string
  name: string
  description: string
  createdAt: string
  updatedAt: string
  memberCount?: number
}

export interface ShareGroupMemberInfo {
  userId: string
  login: string
  displayName: string
  providerId?: string
  createdAt: string
}

export interface KnownUserInfo {
  userId: string
  login: string
  displayName: string
  providerId?: string
  avatar?: string
}

/** 拖曳筆記時使用的 DataTransfer 類型，筆記列與筆記本樹共用 */
export const NOTE_DRAG_MIME = 'application/x-webnote-note'

/**
 * 同頁拖放的記憶體備份。
 *
 * Chromium／WebView2 在 dragover 期間常常不把自訂 MIME 放進 `dataTransfer.types`，
 * `getData` 也只在 drop 時才可靠；若只靠 MIME 判斷，左側筆記本永遠接不到 preventDefault，
 * 看起來就像「拖不起來／放不下去」。同文件內用這份狀態當權威來源即可。
 */
let activeNoteDragPaths: string[] | null = null

export function beginNoteDrag(paths: string[]): void {
  activeNoteDragPaths = paths.length ? [...paths] : null
}

export function endNoteDrag(): void {
  activeNoteDragPaths = null
}

export function getActiveNoteDragPaths(): string[] {
  return activeNoteDragPaths ? [...activeNoteDragPaths] : []
}

/** dragover／drop 時判斷目前是否在拖筆記（優先看記憶體狀態） */
export function isNoteDragEvent(e: DragEvent): boolean {
  if (activeNoteDragPaths?.length) return true
  return Array.from(e.dataTransfer?.types ?? []).includes(NOTE_DRAG_MIME)
}

/** 解析拖曳筆記時的 payload（JSON 陣列），格式錯誤時回傳空陣列 */
export function parseNoteDragPayload(raw: string): string[] {
  try {
    const parsed: unknown = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed.filter((p): p is string => typeof p === 'string' && p.length > 0) : []
  } catch {
    return raw ? [raw] : []
  }
}

/** drop 時取值：先 MIME，空再退回記憶體狀態 */
export function resolveNoteDragPaths(e: DragEvent): string[] {
  const fromMime = parseNoteDragPayload(e.dataTransfer?.getData(NOTE_DRAG_MIME) ?? '')
  if (fromMime.length) return fromMime
  return getActiveNoteDragPaths()
}

/** 拖曳筆記本資料夾（只在桌面版開放）時使用的 DataTransfer 類型 */
export const NOTEBOOK_DRAG_MIME = 'application/x-webnote-notebook'

/** 同 activeNoteDragPaths：dragover 期間 WebView2 不可靠回報自訂 MIME，以記憶體狀態為準 */
let activeNotebookDragPath: string | null = null

export function beginNotebookDrag(path: string): void {
  activeNotebookDragPath = path || null
}

export function endNotebookDrag(): void {
  activeNotebookDragPath = null
}

export function isNotebookDragEvent(e: DragEvent): boolean {
  if (activeNotebookDragPath) return true
  return Array.from(e.dataTransfer?.types ?? []).includes(NOTEBOOK_DRAG_MIME)
}

export function resolveNotebookDragPath(e: DragEvent): string {
  return e.dataTransfer?.getData(NOTEBOOK_DRAG_MIME) || activeNotebookDragPath || ''
}

/** 能否把筆記本 src 放進 targetParent（空字串＝根目錄）：不能放進自己、自己的子孫，或原本就在的上層 */
export function canDropNotebookInto(src: string, targetParent: string): boolean {
  if (!src) return false
  if (targetParent === src || targetParent.startsWith(src + '/')) return false
  const idx = src.lastIndexOf('/')
  const currentParent = idx < 0 ? '' : src.slice(0, idx)
  return currentParent !== targetParent
}
