package model

type NoteSummary struct {
	Path           string   `json:"path"`
	Title          string   `json:"title"`
	Notebook       string   `json:"notebook"`
	Tags           []string `json:"tags"`
	Starred        bool     `json:"starred"`
	Created        string   `json:"created"`
	Modified       string   `json:"modified"`
	Excerpt        string   `json:"excerpt"`
	ThumbnailAsset string   `json:"thumbnailAsset,omitempty"`
	ThumbStatus    string   `json:"thumbStatus,omitempty"` // pending | ready | none
	HasAttachments bool     `json:"hasAttachments"`
	IsPrivate      bool     `json:"isPrivate"`
	ETag           string   `json:"etag"`
}

type AttachmentInfo struct {
	Name       string `json:"name"`
	RelPath    string `json:"relPath"`
	Size       int64  `json:"size"`
	Kind       string `json:"kind"` // image | pdf | code | office | other
	ModifiedAt string `json:"modifiedAt"`
}

// OfficeEditorResponse 提供前端 ONLYOFFICE DocumentEditor 所需的設定（config 已由後端簽章）。
type OfficeEditorResponse struct {
	DocumentServerURL string         `json:"documentServerUrl"`
	Config            map[string]any `json:"config"`
	CanEdit           bool           `json:"canEdit"`
	FileType          string         `json:"fileType"`
}

type NoteDetail struct {
	NoteSummary
	Content     string           `json:"content"`
	ExtraMeta   map[string]any   `json:"extraMeta,omitempty"`
	Attachments []AttachmentInfo `json:"attachments"`
}

type SaveNoteRequest struct {
	Path         string   `json:"path"`
	Notebook     string   `json:"notebook"`
	Title        string   `json:"title" binding:"required"`
	Tags         []string `json:"tags"`
	Starred      bool     `json:"starred"`
	Content      string   `json:"content"`
	ExpectedETag string   `json:"expectedEtag"`
}

type MoveNoteRequest struct {
	TargetNotebook string `json:"targetNotebook"`
	NewTitle       string `json:"newTitle"`
}

type CreateNotebookRequest struct {
	Path string `json:"path" binding:"required"`
}

type RenameNotebookRequest struct {
	Path    string `json:"path" binding:"required"`
	NewName string `json:"newName" binding:"required"`
}

type MoveNotebookRequest struct {
	Path string `json:"path" binding:"required"`
	// TargetParent 為空字串＝搬到根目錄
	TargetParent string `json:"targetParent"`
}

type TrashItem struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Kind       string `json:"kind"` // folder | note | image | file
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modifiedAt"`
	// ID 是 .trash 第一層的項目名稱，還原時使用；只有可還原的項目才有。
	ID           string `json:"id,omitempty"`
	OriginalPath string `json:"originalPath,omitempty"`
	Restorable   bool   `json:"restorable"`
}

type RestoreTrashRequest struct {
	ID string `json:"id" binding:"required"`
}

type RestoreTrashResult struct {
	Kind string `json:"kind"` // note | notebook
	Path string `json:"path"`
}

type NotebookNode struct {
	Path       string          `json:"path"`
	Name       string          `json:"name"`
	NoteCount  int             `json:"noteCount"`
	TotalCount int             `json:"totalCount"`
	IsPrivate  bool            `json:"isPrivate"`
	Children   []*NotebookNode `json:"children"`
}

type PaginatedNotes struct {
	Items  []NoteSummary `json:"items"`
	Total  int           `json:"total"`
	Offset int           `json:"offset"`
	Limit  int           `json:"limit"`
}

type LoginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

type LoginResponse struct {
	Token       string `json:"token"`
	Username    string `json:"username"`
	ExpiresAt   string `json:"expiresAt"`
	AuthEnabled bool   `json:"authEnabled"`
	Mode        string `json:"mode,omitempty"`
}

type PrivateUnlockRequest struct {
	PIN string `json:"pin" binding:"required"`
}

type PrivateSetupRequest struct {
	PIN        string `json:"pin" binding:"required"`
	CurrentPIN string `json:"currentPin,omitempty"`
}

type PrivateUnlockResponse struct {
	PrivateToken string `json:"privateToken"`
	ExpiresAt    string `json:"expiresAt"`
	TTLMinutes   int    `json:"ttlMinutes"`
}

type SystemStatusResponse struct {
	AuthEnabled        bool   `json:"authEnabled"`
	PrivateZoneEnabled bool   `json:"privateZoneEnabled"`
	VaultName          string `json:"vaultName"`
	TotalNotes         int    `json:"totalNotes"`
	LastIndexedAt      string `json:"lastIndexedAt"`
	Mode               string `json:"mode,omitempty"`
	// IndexWarning 非空時表示索引／WAL 狀態異常，前端可提示使用者重建索引（不阻塞 List）
	IndexWarning string `json:"indexWarning,omitempty"`
}

type SSEMessage struct {
	Type      string `json:"type"`
	Path      string `json:"path,omitempty"`
	Timestamp string `json:"timestamp"`
	// Data 為事件的選用結構化內容（例如 clone_progress / clone_done / clone_failed 的 CloneJobInfo）。
	Data any `json:"data,omitempty"`
}

// --- 多用戶 OAuth & Git Workspace DTO ---

// --- 本機 PAT 直連（桌面單機模式）DTO ---

// LocalConnectAccount 為本機直連成功後的遠端帳號資訊（不含 Token）。
type LocalConnectAccount struct {
	Login        string            `json:"login"`
	DisplayName  string            `json:"displayName,omitempty"`
	Email        string            `json:"email,omitempty"`
	Avatar       string            `json:"avatar,omitempty"`
	ProviderType string            `json:"providerType"`
	BaseURL      string            `json:"baseUrl,omitempty"`
	Provider     OAuthProviderInfo `json:"provider"`
}

// LocalConnectionResponse 為 GET/POST /api/v1/local/connection(s) 的回應。
type LocalConnectionResponse struct {
	Connected bool                 `json:"connected"`
	Account   *LocalConnectAccount `json:"account,omitempty"`
	Repos     []RemoteRepoInfo     `json:"repos,omitempty"`
	Warning   string               `json:"warning,omitempty"`
}

type OAuthProviderInfo struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
}

type AuthProvidersResponse struct {
	AuthEnabled          bool                `json:"authEnabled"`
	PasswordLoginEnabled bool                `json:"passwordLoginEnabled"`
	GitAvailable         bool                `json:"gitAvailable"`
	NoteServiceEnabled   bool                `json:"noteServiceEnabled"`
	Providers            []OAuthProviderInfo `json:"providers"`
}

type WorkspaceSummary struct {
	ID           string `json:"id,omitempty"`
	RepoFullName string `json:"repoFullName"`
	Branch       string `json:"branch"`
	IsPrivate    bool   `json:"isPrivate"`
	// Visibility 為 public | internal | private（未知時省略，前端以 isPrivate 推導）
	Visibility     string             `json:"visibility,omitempty"`
	Reused         bool               `json:"reused,omitempty"`
	Status         *GitStatusResponse `json:"status,omitempty"`
	PreviousStatus *GitStatusResponse `json:"previousStatus,omitempty"`

	// 遠端 Git 資訊（顯示於同步頁；授權狀態供 UI 判斷能否同步）。
	ConnectionID  string `json:"connectionId,omitempty"`
	ProviderType  string `json:"providerType,omitempty"`
	ProviderName  string `json:"providerName,omitempty"`
	RemoteLogin   string `json:"remoteLogin,omitempty"`
	RemoteBaseURL string `json:"remoteBaseUrl,omitempty"`
	RemoteLinked  bool   `json:"remoteLinked"`
	AccountActive bool   `json:"accountActive"`
	// LocalOnly 為 true 表示這是尚未連結 Git 遠端、只存在本機的筆記庫。
	LocalOnly bool `json:"localOnly,omitempty"`
}

type ClonedWorkspaceInfo struct {
	ID                 string `json:"id"`
	RepoFullName       string `json:"repoFullName"`
	Branch             string `json:"branch"`
	IsPrivate          bool   `json:"isPrivate"`
	Visibility         string `json:"visibility,omitempty"`
	IsActive           bool   `json:"isActive"`
	Dirty              bool   `json:"dirty"`
	DirtyCount         int    `json:"dirtyCount"`
	Ahead              int    `json:"ahead"`
	Behind             int    `json:"behind"`
	HasUnsyncedChanges bool   `json:"hasUnsyncedChanges"`
	UpdatedAt          string `json:"updatedAt,omitempty"`
	// LocalPath 為筆記副本在磁碟上的目錄（桌面版「打開檔位置」使用）。
	LocalPath string `json:"localPath"`
	// RemoteLinked 為 false 表示目前未與遠端 Git 服務連結（例如已中斷授權或連線已刪除）；
	// 本機筆記仍可開啟編輯，但無法同步。
	RemoteLinked bool `json:"remoteLinked"`
	// LocalOnly 為 true 表示這份副本只存在本機，尚未連結 Git 遠端。
	LocalOnly bool `json:"localOnly,omitempty"`
	// IsDefaultLocal 為 true 表示這是預設本機筆記（位於筆記庫根目錄），不可刪除。
	IsDefaultLocal bool `json:"isDefaultLocal,omitempty"`
	// 遠端 Git 資訊：顯示此副本所屬的帳號／平台，並標示授權是否仍有效。
	ConnectionID  string `json:"connectionId,omitempty"`
	ProviderType  string `json:"providerType,omitempty"`
	ProviderName  string `json:"providerName,omitempty"`
	RemoteLogin   string `json:"remoteLogin,omitempty"`
	RemoteBaseURL string `json:"remoteBaseUrl,omitempty"`
	AccountActive bool   `json:"accountActive"`
}

// GitConnectionInfo 為已登錄的遠端 Git 帳號（不含 Token），供桌面多帳號切換／撤銷授權。
type GitConnectionInfo struct {
	ID           string `json:"id"`
	ProviderID   string `json:"providerId"`
	ProviderType string `json:"providerType"`
	ProviderName string `json:"providerName"`
	BaseURL      string `json:"baseUrl,omitempty"`
	Login        string `json:"login"`
	DisplayName  string `json:"displayName,omitempty"`
	Avatar       string `json:"avatar,omitempty"`
	IsActive     bool   `json:"isActive"`
	UpdatedAt    string `json:"updatedAt,omitempty"`
}

// GitConnectionsResponse 為 GET /api/v1/git/connections 的回應。
type GitConnectionsResponse struct {
	Items []GitConnectionInfo `json:"items"`
}

// LocalVaultInfo 描述桌面單機模式目前使用的本機筆記庫資料夾。
type LocalVaultInfo struct {
	// Path 為目前生效的絕對路徑。
	Path string `json:"path"`
	// Name 為資料夾顯示名稱。
	Name string `json:"name"`
	// Editable 表示這個環境（桌面單機模式）允許從 UI 更換資料夾。
	Editable bool `json:"editable"`
	// GitWorkspaceActive 表示目前已切換到 Git 筆記庫，需先切回本機才能更換資料夾。
	GitWorkspaceActive bool `json:"gitWorkspaceActive"`
	// Persisted 僅在 POST 回應中出現：設定是否已寫入資料庫（下次啟動仍生效）。
	Persisted bool `json:"persisted,omitempty"`
	// ReposPath 為 Git 筆記副本的根目錄（單機模式下為 <本機筆記庫>/repos）。
	ReposPath string `json:"reposPath,omitempty"`
}

type AuthCheckResponse struct {
	Authenticated        bool               `json:"authenticated"`
	AuthEnabled          bool               `json:"authEnabled"`
	Mode                 string             `json:"mode"` // "local" | "oauth"
	UserID               string             `json:"userId,omitempty"`
	Username             string             `json:"username,omitempty"`
	Login                string             `json:"login,omitempty"`
	Avatar               string             `json:"avatar,omitempty"`
	Provider             *OAuthProviderInfo `json:"provider,omitempty"`
	HasWorkspace         bool               `json:"hasWorkspace"`
	Workspace            *WorkspaceSummary  `json:"workspace,omitempty"`
	PrivateZoneEnabled   bool               `json:"privateZoneEnabled"`
	PrivatePinConfigured bool               `json:"privatePinConfigured"`
	PrivateUnlocked      bool               `json:"privateUnlocked"`
	GitAvailable         bool               `json:"gitAvailable"`
	IsAdmin              bool               `json:"isAdmin"`
	// VaultSetupRequired：桌面版首次啟動、尚未選過本機筆記庫時為 true，前端會先導到選庫頁。
	VaultSetupRequired bool `json:"vaultSetupRequired,omitempty"`
	// LocalOAuthBase：桌面單機模式的固定 OAuth 回呼服務位址（http://127.0.0.1:53682）；
	// 未啟動（例如埠被占用）時為空字串，前端据此停用「Git 服務授權」。
	LocalOAuthBase string `json:"localOAuthBase,omitempty"`
	// LocalConnected：桌面單機模式是否已有可用的 Git 連線（PAT 或單機 OAuth）。
	LocalConnected bool `json:"localConnected,omitempty"`
	// LocalNotebook：使用者已選擇先把筆記存在本機，尚未連結 Git 也可以使用。
	LocalNotebook bool `json:"localNotebook,omitempty"`
	// ServiceURL/ServiceEnabled：桌面單機模式設定的 git-note service（web 版）。
	// 啟用後才能使用 service OAuth 與分享功能；web 模式本身即 service，不使用此欄位。
	ServiceURL        string `json:"serviceUrl,omitempty"`
	DefaultServiceURL string `json:"defaultServiceUrl,omitempty"`
	ServiceEnabled    bool   `json:"serviceEnabled,omitempty"`
	// AllowPublicRepos：系統政策是否允許使用 public / internal 儲存庫。
	// false 時前端提示「僅能選擇私人儲存庫」，非 private 儲存庫不可選。
	AllowPublicRepos bool `json:"allowPublicRepos"`
	// NoteServiceEnabled：web 部署是否開放筆記服務；false 時此站僅提供授權服務。
	NoteServiceEnabled bool `json:"noteServiceEnabled"`
	// RemoteBaseURL：目前 Git 連線的平台網址（例如 https://github.com、http://192.168.8.8:30009）。
	RemoteBaseURL string `json:"remoteBaseUrl,omitempty"`
}

// --- Admin OAuth Provider 設定 DTO（永不含 clientSecret） ---

type AdminAllowRuleDTO struct {
	Any   bool     `json:"any"`
	Users []string `json:"users,omitempty"`
}

type AdminOAuthProvider struct {
	ID              string            `json:"id"`
	Type            string            `json:"type"`
	Name            string            `json:"name"`
	BaseURL         string            `json:"baseUrl"`
	InternalURL     string            `json:"internalUrl,omitempty"`
	ClientID        string            `json:"clientId"`
	HasClientSecret bool              `json:"hasClientSecret"`
	CAFile          string            `json:"caFile,omitempty"`
	Scopes          string            `json:"scopes,omitempty"`
	Allow           AdminAllowRuleDTO `json:"allow"`
	Enabled         bool              `json:"enabled"`
	CallbackURL     string            `json:"callbackUrl,omitempty"`
	CreatedAt       string            `json:"createdAt,omitempty"`
	UpdatedAt       string            `json:"updatedAt,omitempty"`
}

type AdminOAuthProviderUpsertRequest struct {
	ID           string            `json:"id"`
	Type         string            `json:"type" binding:"required"`
	Name         string            `json:"name"`
	BaseURL      string            `json:"baseUrl"`
	InternalURL  string            `json:"internalUrl"`
	ClientID     string            `json:"clientId" binding:"required"`
	ClientSecret string            `json:"clientSecret"`
	CAFile       string            `json:"caFile"`
	Scopes       string            `json:"scopes"`
	Allow        AdminAllowRuleDTO `json:"allow"`
	Enabled      *bool             `json:"enabled"`
}

type AdminOAuthProviderPatchRequest struct {
	Enabled *bool              `json:"enabled"`
	Allow   *AdminAllowRuleDTO `json:"allow"`
}

// AdminSystemSettingsResponse 系統設置（永不含密碼明文／雜湊）。
type AdminSystemSettingsResponse struct {
	AdminUsername           string `json:"adminUsername"`
	UsingDefaultCredentials bool   `json:"usingDefaultCredentials"`
	PublicBaseURL           string `json:"publicBaseUrl"`
	// ServiceURL/ServiceEnabled 僅桌面單機模式使用；web 模式不使用。
	ServiceURL        string `json:"serviceUrl"`
	DefaultServiceURL string `json:"defaultServiceUrl"`
	ServiceEnabled    bool   `json:"serviceEnabled"`
	// ImportMaxMB 為 web 部署匯入外部筆記（.nsx／.enex）的單檔上限（MB）。
	ImportMaxMB int `json:"importMaxMb"`
	// NoteServiceEnabled 為 web 部署是否開放筆記服務；false 時僅提供授權服務。
	NoteServiceEnabled bool `json:"noteServiceEnabled"`
}

// AdminSystemSettingsUpdateRequest 更新系統管理員帳密與／或 public_base_url。
// AdminPassword 空字串＝不改密碼；首次自訂時必填。
// PublicBaseURL 以指標區分「未送」與「送空以清空」。
type AdminSystemSettingsUpdateRequest struct {
	AdminUsername  *string `json:"adminUsername"`
	AdminPassword  *string `json:"adminPassword"`
	PublicBaseURL  *string `json:"publicBaseUrl"`
	ServiceURL     *string `json:"serviceUrl"`
	ServiceEnabled *bool   `json:"serviceEnabled"`
	ImportMaxMB    *int    `json:"importMaxMb"`
	// NoteServiceEnabled 關閉後此站僅提供授權服務（不開放非管理員登入，保留既有資料）。
	NoteServiceEnabled *bool `json:"noteServiceEnabled"`
}

type RemoteRepoInfo struct {
	ID       string `json:"id"`
	FullName string `json:"fullName"`
	Name     string `json:"name"`
	Private  bool   `json:"private"`
	// Visibility 為 public | internal | private；internal 為組織內部（所有已登入用戶可見），不等同 private。
	Visibility string `json:"visibility,omitempty"`
	// BlockedReason 非空代表依系統政策不可選擇 / Clone / 連結此儲存庫（例如 allow_public_repos=false 時的 public / internal）。
	BlockedReason string `json:"blockedReason,omitempty"`
	// VisibilityWarning 非空代表允許使用，但需提示風險（allow_public_repos=true 時的 public / internal）。
	VisibilityWarning  string `json:"visibilityWarning,omitempty"`
	DefaultBranch      string `json:"defaultBranch"`
	SizeKB             int64  `json:"sizeKb"`
	UpdatedAt          string `json:"updatedAt,omitempty"`
	Description        string `json:"description,omitempty"`
	ClonedLocally      bool   `json:"clonedLocally,omitempty"`
	IsActive           bool   `json:"isActive,omitempty"`
	DirtyCount         int    `json:"dirtyCount,omitempty"`
	Ahead              int    `json:"ahead,omitempty"`
	Behind             int    `json:"behind,omitempty"`
	HasUnsyncedChanges bool   `json:"hasUnsyncedChanges,omitempty"`
}

type WorkspaceReposResponse struct {
	Items            []RemoteRepoInfo      `json:"items"`
	ClonedWorkspaces []ClonedWorkspaceInfo `json:"clonedWorkspaces"`
	CurrentWorkspace *WorkspaceSummary     `json:"currentWorkspace,omitempty"`
	CurrentStatus    *GitStatusResponse    `json:"currentStatus,omitempty"`
	// ActiveCloneJob 為該用戶目前進行中的 clone / 切換任務；頁面刷新後據此接續顯示進度。
	ActiveCloneJob *CloneJobInfo `json:"activeCloneJob,omitempty"`
	// RemoteError 非空表示遠端儲存庫清單無法取得（例如離線或授權失效）；本機已 Clone 清單仍會回傳。
	RemoteError string `json:"remoteError,omitempty"`
}

// Clone 任務狀態常數。
const (
	CloneStatusPreparing = "preparing" // 準備中（查詢儲存庫、檢查權限與配額）
	CloneStatusCloning   = "cloning"   // 下載中（git clone --progress）
	CloneStatusSwitching = "switching" // 切換工作區中（寫入 DB、載入索引）
	CloneStatusDone      = "done"
	CloneStatusFailed    = "failed"
)

// CloneJobInfo 為對前端公開的 clone 任務快照（不含 token 與本機路徑）。
type CloneJobInfo struct {
	ID           string `json:"id"`
	RepoFullName string `json:"repoFullName"`
	// Branch 為本次 clone 指定的遠端分支；空字串代表使用預設分支。
	Branch     string            `json:"branch,omitempty"`
	Status     string            `json:"status"`
	Percent    int               `json:"percent"`
	Detail     string            `json:"detail,omitempty"`
	Error      string            `json:"error,omitempty"`
	ErrorCode  string            `json:"errorCode,omitempty"`
	StartedAt  string            `json:"startedAt"`
	FinishedAt string            `json:"finishedAt,omitempty"`
	Workspace  *WorkspaceSummary `json:"workspace,omitempty"`
}

// CloneJobsStateResponse 為 GET /workspace/clone-jobs/active 的回應。
type CloneJobsStateResponse struct {
	Active *CloneJobInfo `json:"active"`
	Last   *CloneJobInfo `json:"last"`
}

// StartCloneJobResponse 為 POST /workspace/select 的 202 回應（首次 Clone / 進行中任務接續）。
// 若本機已有可重用副本，同一端點改回 200 + WorkspaceSummary（同步快速路徑）。
type StartCloneJobResponse struct {
	JobID    string       `json:"jobId"`
	Existing bool         `json:"existing"` // true 代表同一儲存庫已有進行中任務（冪等回傳）
	Job      CloneJobInfo `json:"job"`
}

type CreateRepoRequest struct {
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
}

type SelectWorkspaceRequest struct {
	RepoFullName string `json:"repoFullName" binding:"required"`
	// Branch 為首次 Clone 時要切出的遠端分支；空字串代表使用預設分支。
	// 分支選定後固定於該副本，不提供切換。
	Branch string `json:"branch"`
}

// RepoBranchInfo 為遠端儲存庫的一個分支選項。
type RepoBranchInfo struct {
	Name      string `json:"name"`
	IsDefault bool   `json:"isDefault,omitempty"`
}

// RepoBranchesResponse 為 GET /workspace/branches 的回應。
type RepoBranchesResponse struct {
	DefaultBranch string           `json:"defaultBranch"`
	Items         []RepoBranchInfo `json:"items"`
}

type GitChangedFile struct {
	Path   string `json:"path"`
	Status string `json:"status"` // modified | added | deleted | renamed | untracked
}

type GitLargeFile struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

type GitStatusResponse struct {
	RepoFullName  string           `json:"repoFullName"`
	Branch        string           `json:"branch"`
	IsPrivate     bool             `json:"isPrivate"`
	HasUpstream   bool             `json:"hasUpstream"`
	Ahead         int              `json:"ahead"`
	Behind        int              `json:"behind"`
	Dirty         bool             `json:"dirty"`
	ChangedFiles  []GitChangedFile `json:"changedFiles"`
	LargeFiles    []GitLargeFile   `json:"largeFiles"`
	HasGitIgnore  bool             `json:"hasGitIgnore"`
	PrivateNotice string           `json:"privateNotice,omitempty"`
	// RestoredPath 僅在 /workspace/discard 回傳：若被還原的是一篇被搬移過的筆記，
	// 這裡是它被還原回的原始（HEAD）路徑，前端據此重新選取該筆記。
	RestoredPath string `json:"restoredPath,omitempty"`
	// RemovedPath 僅在 /workspace/discard 回傳：指定的筆記路徑在還原後已不存在
	// （例如新增未提交的筆記被刪除，或搬移後的新路徑被移除）。
	RemovedPath string `json:"removedPath,omitempty"`
}

type GitPullRequest struct {
	Autostash bool `json:"autostash"`
}

type GitConflictCopy struct {
	OriginalPath string `json:"originalPath"`
	ConflictPath string `json:"conflictPath"`
}

type GitPullResponse struct {
	UpToDate  bool              `json:"upToDate"`
	Strategy  string            `json:"strategy"` // none | fast-forward | merge
	Updated   []string          `json:"updated"`
	Conflicts []GitConflictCopy `json:"conflicts"`
	Status    GitStatusResponse `json:"status"`
}

type GitCommitRequest struct {
	Message           string `json:"message" binding:"required"`
	ConfirmLargeFiles bool   `json:"confirmLargeFiles"`
}

type GitCommitResponse struct {
	CommitSHA string            `json:"commitSha"`
	Warnings  []string          `json:"warnings,omitempty"`
	Status    GitStatusResponse `json:"status"`
}

type GitPushResponse struct {
	Status GitStatusResponse `json:"status"`
}

// GitDiscardRequest 捨棄單一路徑（或筆記）的未提交變更。
type GitDiscardRequest struct {
	Path string `json:"path" binding:"required"`
}

// GitFileDiffResponse 單檔相對 HEAD 的對照素材（全文，非 unified patch）。
type GitFileDiffResponse struct {
	Path    string `json:"path"`
	Status  string `json:"status"` // modified | added | deleted | untracked | renamed | clean
	OldText string `json:"oldText"`
	NewText string `json:"newText"`
	Binary  bool   `json:"binary"`
}

// --- 分享 / 群組 DTO ---

type CreateShareRequest struct {
	TargetType string   `json:"targetType" binding:"required"` // note | notebook
	TargetPath string   `json:"targetPath" binding:"required"`
	Access     string   `json:"access" binding:"required"` // public | users | groups
	UserIDs    []string `json:"userIds,omitempty"`
	Logins     []string `json:"logins,omitempty"`
	GroupIDs   []string `json:"groupIds,omitempty"`
}

type ShareInfo struct {
	ID          string   `json:"id"`
	OwnerUserID string   `json:"ownerUserId"`
	WorkspaceID string   `json:"workspaceId"`
	TargetType  string   `json:"targetType"`
	TargetPath  string   `json:"targetPath"`
	Access      string   `json:"access"`
	Revoked     bool     `json:"revoked"`
	CreatedAt   string   `json:"createdAt"`
	UpdatedAt   string   `json:"updatedAt"`
	HasToken    bool     `json:"hasToken,omitempty"`
	UserIDs     []string `json:"userIds,omitempty"`
	Logins      []string `json:"logins,omitempty"`
	GroupIDs    []string `json:"groupIds,omitempty"`
	// Token 僅在建立公開分享時回傳一次
	Token string `json:"token,omitempty"`
	// PublicURL 建立公開分享時附帶的前端路徑提示
	PublicURL string `json:"publicUrl,omitempty"`
}

type ShareListResponse struct {
	Items                   []ShareInfo `json:"items"`
	CrossUserSharingEnabled bool        `json:"crossUserSharingEnabled"`
}

type CreateShareGroupRequest struct {
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
}

type UpdateShareGroupRequest struct {
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
}

type ShareGroupInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	MemberCount int    `json:"memberCount,omitempty"`
}

type ShareGroupMemberInfo struct {
	UserID      string `json:"userId"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName"`
	ProviderID  string `json:"providerId,omitempty"`
	CreatedAt   string `json:"createdAt"`
}

type AddShareGroupMemberRequest struct {
	UserID string `json:"userId"`
	Login  string `json:"login"`
}

type KnownUserInfo struct {
	UserID      string `json:"userId"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName"`
	ProviderID  string `json:"providerId,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
}
