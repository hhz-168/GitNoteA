# GitNoteA

[English](README.md) | **繁體中文**

<p align="center"><img src="website/icon.png" alt="GitNoteA logo" width="180"></p>

<p>
  <a href="https://play.google.com/store/apps/details?id=com.houzin.webnote"><img alt="在 Google Play 下載" height="48" src="https://play.google.com/intl/en_us/badges/static/images/badges/en_badge_web_generic.png"></a>
  <a href="https://apps.apple.com/app/id6847225872"><img alt="在 App Store 下載" height="48" src="https://developer.apple.com/assets/elements/badges/download-on-the-app-store.svg"></a>
  <a href="https://github.com/hhz-168/GitNoteA/releases/latest"><img alt="桌面版下載（Windows、macOS、Linux）" height="48" src="https://img.shields.io/badge/Desktop-Windows%20%7C%20macOS%20%7C%20Linux-blue?style=for-the-badge"></a>
</p>


🌐 **官方網站**：https://hhz-168.github.io/GitNoteA/

![GitNoteA](assets/readme-mockup.png)

## Screenshots

| | |
|---|---|
| ![Write and find fast](assets/gitnotea-feature-1.png) | ![Plain Markdown with images](assets/gitnotea-feature-2.png) |
| ![Full-text search](assets/gitnotea-feature-3.png) | ![Themes, including dark](assets/gitnotea-feature-4.png) |

類 Synology Note Station / Evernote 三欄式 Web 雲端筆記系統，原生相容 Obsidian Markdown 筆記庫（`YAML Frontmatter` + `attachments/` 相對路徑），同時支援：
1. **單人 Local 模式**：直接掛載本機 Obsidian Vault，透過 `fsnotify` + `SSE` 與本機工具雙向即時共存。
2. **多用戶 Git + OAuth 模式**：每位使用者以 **GitHub / GitLab / Gitea (Forgejo)** OAuth 登入，將自己 Git 帳號下的儲存庫當作私人雲端筆記庫，並支援手動 `Fetch / Pull / Commit / Push`。

## 架構亮點

- **後端（Go 純原生無 CGO）**：`Gin` + `Goldmark` + `YAML v3`（無損保留自訂 Frontmatter）+ `modernc.org/sqlite` **FTS5 `trigram` 全文檢索** + `fsnotify`（Local 模式）+ `SSE`（依使用者隔離）。
- **多租戶隔離**：`WorkspaceManager` 為每位 OAuth 使用者維護獨立的 Git 本機副本（web／多用戶：`<RootDir>/<user_id>/repos/<連線>/<庫名>`；桌面單機：`<本機筆記庫>/repos/<連線>/<庫名>`）與獨立 `index.db`，閒置時自動回收 SQLite Handle 與記憶體但不刪除工作副本；所有檔案存取皆有跨工作區前綴碰撞與 Symlink 逃逸防護。
- **前端（Vue 3 Monorepo 元件化）**：
  - `@webnote/shared-types`：前後端共用 DTO 與相對路徑映射工具。
  - `@webnote/ui`：可拖拉寬度三欄佈局、`FolderTree`、`NoteCardList`、附件燈箱/PDF/Code 預覽、`Ctrl+K` 全文檢索、私密區設定與解鎖彈窗。
  - `@webnote/editor`：`TipTap v2` + `tiptap-markdown`，支援所見即所得/原始碼切換與剪貼簿貼圖自動存檔至 `attachments/`。
- **雙層安全防護**：
  - OAuth Access / Refresh Token 以 `AES-256-GCM` 加密存於 `app.db`，不進入 JWT、不寫入 `.git/config` 或日誌；Git 操作由內嵌的純 Go `go-git` 引擎執行，憑證只在記憶體中透過 HTTP Auth 傳遞，不經過命令列、不啟用 hooks 與 submodule。
  - > **私密區功能目前停用**（`private_zone.enabled=false`，程式碼保留）：`_private/` 只是一般資料夾，不要求 PIN、不顯示鎖頭；私密筆記權限由 Git 服務端（Gitea/GitLab）設定。如需重新啟用，將 `private_zone.enabled` 設為 `true`。以下為啟用時的行為：
  - `_private/` 私密筆記區：Local 模式使用設定檔 PIN；OAuth 多用戶模式由每位使用者首次使用時自行設定個人 PIN（雜湊存於 `users` 表），`privateToken` JWT 與 `ONLYOFFICE` ref 皆綁定使用者與工作區 ID。

## 快速啟動（Windows 單一執行檔）

```powershell
# 1. 複製設定檔並調整設定（支援純 Local 模式或加上 OAuth Providers）
Copy-Item config.example.yaml config.yaml
Copy-Item .env.example .env

# 2. 一鍵打包前後端為單一執行檔（dist\houzin-webnote.exe；這是 web／Docker 部署用，日常開發不需要跑）
powershell -ExecutionPolicy Bypass -File .\scripts\build.ps1

# 3. 啟動伺服器（務必以專案根目錄為 cwd；瀏覽器開啟 http://localhost:8080）
powershell -ExecutionPolicy Bypass -File .\scripts\run.ps1
# 或手動：在專案根目錄執行 .\dist\houzin-webnote.exe（勿在 dist\ 內雙擊／啟動）
```

> 注意：exe 會依 cwd 讀取根目錄的 `.env`、`config.yaml`、`data/`；若從 `dist\` 啟動會讀到空 DB、載不到 `.env`。`scripts\run.ps1` 會先 Stop 舊行程再以根目錄 `Start-Process`。Git 同步由純 Go `go-git` 引擎內嵌執行（`CGO_ENABLED=0` 可編譯），**不需安裝系統 `git`**，Desktop 與行動端可共用同一套引擎；工作區仍是標準 Git 儲存庫，必要時可用 `git` CLI 接手檢視或救援。

## 桌面版（Tauri v2）

Go 後端以 sidecar 形式執行，Rust 殼層負責開關視窗與行程生命週期；前端從 WebView 載入，API 位址由宿主在頁面載入前注入（`window.__WEBNOTE_API_BASE__`）。

```powershell
# 日常開發：一律用 dev 模式（先編譯 sidecar，再啟動 Vite + Tauri dev，同時拉起 Go 熱重載 watcher）
powershell -ExecutionPolicy Bypass -File .\scripts\dev-desktop.ps1
```

```bash
# macOS（mac_desktop 分支）／Linux（含 WSL2 + WSLg）：同一支 bash 腳本
bash scripts/dev-desktop.sh
```

- macOS 需要 Xcode Command Line Tools（WebKit 由系統提供）與 Rust 工具鏈；腳本會自動依 `darwin-arm64`／`darwin-amd64` 建置 sidecar。資料目錄與金鑰沿用 macOS 慣例：`~/Library/Application Support/com.houzin.webnote`、Keychain。

> ### 開發原則（重要）
>
> - **一律用 dev 模式開發**：`scripts\dev-desktop.ps1` 跑著就改、就存。Vue／TS／樣式由 Vite HMR 即時套用；Go 改動由 watcher 自動重建 sidecar 並重載頁面。**不需要 rebuild，也不需要重啟 App。**
> - **不主動建置安裝包**：除非使用者明確說「build 安裝檔／產安裝包」，否則**不要**執行 `scripts\build-desktop.ps1`、`scripts\build-desktop.mjs`，也不要產出 NSIS / MSI / 可攜 zip。正式安裝包只在被要求時才建置。
> - 正式版（release）的前端被 `go:embed` 編進 sidecar 執行檔，換程式碼一定要重新編譯——這就是為什麼日常不走 release 版。

腳本啟動前會停止既有桌面實例與占用 5173 的殘留 Vite，避免 `single-instance` 或埠衝突。若想不佔前景終端（放著一直跑）：

```powershell
Start-Process powershell -ArgumentList '-ExecutionPolicy','Bypass','-File','scripts\dev-desktop.ps1' -WorkingDirectory <repo根> -WindowStyle Minimized
```

### 熱重載與「改了就生效」的範圍

| 改的東西 | 需要重啟嗎 | 速度 |
| --- | --- | --- |
| Vue／TS／樣式（`web/`） | 否，Vite HMR 即時套用 | 幾乎即時 |
| Go 後端（`internal/` `cmd/` `pkg/`、`go.mod`/`go.sum`） | 否，watcher 自動重建 sidecar 後殼層重啟 sidecar＋重載頁面（埠會變） | 約 3–5 秒 |
| Rust 殼層（`src-tauri/`）、`tauri.conf.json` | 是，Tauri 會整個重編並重啟 App | 增量 10–30 秒；全新編譯數分鐘 |

- Vite 綁定 `127.0.0.1:5173`（避免 WebView2 以 IPv4 連不到），並 `strictPort`（埠被占就失敗，不會偷偷換埠載到錯的頁）。
- Go 熱重載目標是 `src-tauri/target/debug/dev-sidecar/`，刻意放在被 cargo 監看的 `binaries/` 之外；在 `binaries/` 原地覆寫會觸發 `tauri dev` 重編，並在 Windows 上撞到「檔案暫缺」而崩潰。
- **日常改前後端不需要重啟 App**：dev 跑著就改、就存，等 HMR／watcher 消化即可。

### 首次啟動很慢？（只有第一次）

首跑要編譯整個 Rust 相依樹＋Go sidecar，可能 3–5 分鐘；之後有 `src-tauri/target/` 快取，熱啟動約 15 秒內出現視窗。加速方式：

- **不要 `cargo clean`**、也不要把 `src-tauri/target/` 當垃圾清掉（目前約 5–6 GB，是換速度的取捨）。
- 只改 Go 時別去碰 `src-tauri/`：一改 Rust 檔案就會觸發重編。
- **日常 debug 建議一直開著桌面 dev**：改 Vue／Go 都會自動生效（見上表），關掉再開反而要等 sidecar 重建與 15 秒啟動。
- 若只想快速調「不涉及工作台登入」的前端畫面（登入頁、分享閱讀頁等），可另開一個常駐 Go 服務 `go run ./cmd/server`（預設 8080），再 `pnpm --filter @webnote/web dev` 後用瀏覽器開 `http://localhost:5173`（`vite.config` 的 `/api` 已代理到 8080）。但工作台（貼圖、筆記編輯）在 web 模式要走 OAuth＋workspace，實務上直接用桌面 dev 較快。

### 桌面版行為（單機模式）

- **必須有 Git 筆記庫才能進工作台**：未連 Git → 停在「Git 連線／授權」；已連線但尚未選定庫 → 停在「選擇筆記庫」（Clone 或建立）。沒有「本機筆記」入口。
- **Git 副本位置**：所有 Git 副本存在「Git 副本位置」資料夾底下的 `repos/`（可在設定頁更換）。更換位置時**整包搬移**並重建索引，Git 授權不受影響；進行中顯示進度並鎖住其它設定操作。
- **分享改為匯出 PDF**：桌面版不與 git-note service（web 版）通訊。筆記的「分享」改為「匯出 PDF」——把筆記 HTML 寫成暫存檔交系統瀏覽器自動列印，使用者選「另存為 PDF」（App 內 JS 列印會拖垮 WebView2，故改走瀏覽器）；目錄分享按鈕不顯示。web 版的分享功能不受影響。
  **行動端（Android）同一顆按鈕走系統列印**：把同一份 HTML 交給 `PrintManager`（`GitNoteAFiles.printPdf`），使用者選「另存為 PDF」即得向量 PDF（可選字、字型走系統）。不再呼叫 `open_print_page` —— Tauri opener 在 Android 的 `open_path` 會以字串傳參而反序列化失敗，實測直接報錯。
- **設定頁（`/settings`）**：Git 帳號、Git 副本位置（含在檔案總管開啟）、搜尋索引重建、本機服務重啟。Git 授權管理等入口統一收斂到此頁與選庫頁的「管理 Git 授權」。
  **行動端只留 Git 帳號與搜尋索引**：筆記庫固定在 App 私有目錄（`filesDir/vault`），沒有資料夾選擇器、沒有檔案總管、後端在進程內也無法重啟，因此「Git 副本位置」「Office 文件開啟方式」「本機服務」三區在行動端一律隱藏（`v-if="!mobile"`）。

前置需求：

- Rust 工具鏈：`winget install --id Rustlang.Rustup -e`（macOS／Linux 用 [rustup.rs](https://rustup.rs)）。
- Windows 需 Visual Studio 的 **C++ 建置工具**（MSVC linker）與 WebView2（Win10/11 內建）。

資料與日誌位置（Tauri 依 `bundle.identifier = "com.houzin.webnote"` 決定）：

- Windows：`%APPDATA%\com.houzin.webnote`、日誌 `%LOCALAPPDATA%\com.houzin.webnote\logs\sidecar.log`
- macOS：`~/Library/Application Support/com.houzin.webnote`、日誌 `~/Library/Logs/com.houzin.webnote`
- Linux：`$XDG_DATA_HOME/com.houzin.webnote`、日誌 `$XDG_DATA_HOME/com.houzin.webnote/logs`

桌面版以 `--standalone` 啟動：不需要 WebNote 帳號，身分固定為 `local`，遠端 Git 走 PAT 直連；關閉視窗時以「關閉 sidecar stdin」觸發優雅關閉（SQLite WAL 會 checkpoint），若 5 秒內未結束才強制終止。

## 管理員與 OAuth 系統設置

- **系統管理員**：首次預設帳密 **`admin` / `admin`**（不受 `password_login_enabled: false` 影響）。請於 **系統設置** 變更；自訂後以 DB 為準（密碼 bcrypt），舊密碼立即失效。
- 登入 `/login/admin` 後開啟 **系統設置**（`/admin/settings`），可改管理員帳密、`public_base_url`，以及新增／編輯 GitHub／GitLab／Gitea Provider；**改完立即生效，不必重啟**。
- 管理員帳密、`public_base_url` 與 Provider 設定優先持久化於 `app.db`（secret AES 加密；API **永不回傳明文密碼／secret**）。`config.yaml` 的 `auth.providers[]` 僅在 **DB 尚無設定時首次自動匯入**；Docker 以 `:ro` 掛載 yaml 時也不會寫回檔案。
- 額外管理員可寫在 `auth.admins`（本機帳號名或 OAuth login／remote_user_id）。需設定 `WEBNOTE_TOKEN_KEY`。

## 設定 OAuth Providers（GitHub / GitLab / Gitea / Forgejo）

建議優先用 Admin UI。若要以 yaml 做首次匯入，回調網址（Redirect / Callback URI）格式為：

```text
<auth.public_base_url>/api/v1/auth/oauth/<provider_id>/callback
```

例如 `public_base_url: "https://note.company.com"`、`provider id: company-gitea` 時，回調網址為：
`https://note.company.com/api/v1/auth/oauth/company-gitea/callback`

### 1. GitHub（OAuth App）
1. 前往 **GitHub → Settings → Developer settings → OAuth Apps → New OAuth App**。
2. `Authorization callback URL` 填入：`https://your-domain/api/v1/auth/oauth/github/callback`（`<provider_id>` 需與設定中的 `id` 一致）。
3. 取得 `Client ID` 與 `Client Secret`，於 Admin UI 新增或寫入 yaml 供首次匯入。
4. **登入允許規則**：`allow` 可設 `any`（全允許）或 `{ users: [...] }` 白名單。**預設建議 `allow: any`（含 github.com）**；可用 Admin UI 調整。公網部署可改白名單或僅內網開放。

### 2. GitLab（自建或 gitlab.com）
1. 前往 **User Settings / Admin Area → Applications → Add new application**。
2. `Redirect URI` 填入：`https://your-domain/api/v1/auth/oauth/<provider_id>/callback`。
3. 勾選 Scope：**`api`**（需具備讀寫儲存庫及建立私人儲存庫權限），保留 Confidential 為開啟狀態。
4. 若為內網 HTTPS 自簽憑證，可在設定指定 `ca_file`，並可視容器網路拓撲分開填寫 `base_url`（瀏覽器用）與 `internal_url`（後端 Git 引擎用）。

### 3. Gitea / Forgejo（自建實例）
1. 前往 **使用者設定 → 應用程式 → 管理 OAuth2 應用程式 → 建立新的 OAuth2 應用程式**。
2. `重新導向 URI` 填入：`https://your-domain/api/v1/auth/oauth/<provider_id>/callback`。
3. 建立後取得 Client ID / Client Secret，於 Admin UI 新增或寫入 yaml 供首次匯入。

## 更換 Git 平台／公司實例

當公司換 Gitea／GitLab 主機、或要改接另一個 Git 平台時，**優先用 Admin UI**（管理員登入 → 系統設置）新增或編輯 Provider；改完熱更新，通常**不必重啟**。亦可在空庫時用 `config.yaml` 的 `auth.providers[]` 做首次匯入（詳細欄位見 `config.example.yaml`）。

### 操作步驟

1. **在目標平台註冊 OAuth 應用**  
   回調（Redirect / Callback）URI：
   ```text
   <auth.public_base_url>/api/v1/auth/oauth/<provider_id>/callback
   ```
   GitLab 請勾選 Scope **`api`**。`provider_id` 必須與設定中的 `id` 一致。

2. **於 Admin UI 新增／編輯 Provider（或 yaml 首次匯入）**
   - `type`：`gitea`｜`gitlab`｜`github`
   - `base_url`：瀏覽器跳轉用；容器／內網可另設 `internal_url` 供後端 Git 引擎使用
   - `client_id`／`client_secret`：編輯時 secret 留空＝保留原值
   - `allow`：`any` 或白名單；公司 Gitea 本來就可 `any`

3. **依情境調整**
   - **換另一家公司 Gitea**：改 `base_url`（與可選的 `internal_url`）＋新 OAuth 憑證即可。若一併改 `id`，系統會視為**全新身分**（見下方注意事項）。
   - **改接 GitLab**：`type: gitlab`，平台端 Redirect URI 同上格式，Scope 選 `api`。
   - **並存多個 Provider**（含同 type 多台）：新增多筆；登入頁會出現對應多個按鈕。

4. **套用**
   - Admin UI：儲存後立即生效
   - 僅改 yaml 首次匯入／救災：需清空 DB 中對應設定或使用全新 `app.db` 後再啟動；Docker yaml 可維持 `:ro`

### 注意事項

- **使用者身分**鍵為 `(provider_id, remote_user_id)`。變更 `provider_id` 或換到另一個遠端帳號，等於新使用者；舊工作區不會自動掛到新身分下。
- **舊 clone 不會自動遷移**：換平台後需重新登入並選擇／Clone 儲存庫；`data/users/...` 下的舊工作副本仍保留在磁碟，不會自動搬移或刪除。
- **`WEBNOTE_TOKEN_KEY`**：OAuth Token 與 Admin provider secret 加密金鑰；部署環境請保持穩定，勿隨意更換（更換後既有密文將無法解密）。
- **私密區**（`private_zone`）目前預設停用；私密筆記權限請在 Git 服務端控管。
- **已知限制**：首次仍為 bootstrap `admin` / `admin`（請儘快在系統設置改掉）；單實例熱更新假設。


## 手動 Git 同步原則（不會自動 Commit / Push）

- 編輯、新增、刪除或移動筆記僅會寫入該使用者的本機工作副本與 SQLite 索引，**不會**自動產生 Git Commit 或推送至遠端。
- 請點擊上方工具列的 Git 儲存庫按鈕開啟同步面板，手動執行 **Fetch**、**Pull**、**Commit**（輸入提交訊息）與 **Push**。
- 若遠端與本機修改分叉並發生衝突，Pull 合併會自動保留遠端版本，並將本機衝突內容另存為 `原檔名 (衝突 時間).md`，絕不靜默覆蓋任何一方；Push 被拒絕時不會強制覆寫（禁止 force push），請先 Pull 整合後再 Push。

### Git 引擎與已知限制

Git 操作由內嵌的純 Go `go-git`（v5.19.4）執行，**不需系統 `git`**；工作區仍是標準 Git 儲存庫，必要時可用 `git` CLI 檢視或救援。

目前**不支援**：Git LFS、submodule、SSH 傳輸（僅 http/https）、rebase、Git hooks、`sha256` 物件格式與 `reftable` ref 儲存。偵測到 LFS／sha256／reftable 時 API 會回 `UNSUPPORTED_REPO`，且不會破壞既有工作區。

go-git 沒有 reflog；Pull 前會建立 `refs/webnote/backup/<時間>-pre-pull-ff|pre-pull-merge`（保留最新 20 個），可用 `git show <ref>` 或 `git reset` 找回先前的 HEAD。

## Docker / 群暉 Synology NAS 部署

以下是以 Docker Compose 部署 Web 服務的重點摘要（NAS 路徑、OAuth App 回呼等細節依各自環境調整）。

Dockerfile 的 Runtime 映像只預載 `ca-certificates` 與 `tzdata`，**不再安裝 `git`**（Git 能力已內嵌於執行檔）；映像在建置階段已把前端 `go:embed` 進 `cmd/server`，對外只需開一個服務埠（預設 `8080`）。若 NAS 是 ARM 架構（`uname -m` 為 `aarch64`），需自行調整 Dockerfile 內的 `GOARCH`。

`docker-compose.yml` 已將宿主機的 `./config.yaml` 以唯讀方式掛載到容器 `/app/config.yaml`（**該檔案必須先存在**，可由 `config.example.yaml` 複製）。容器內沒有 `.env`，`config.yaml` 內的 `${VAR}` 由 compose 的 `environment` 傳入，因此請在宿主機 `.env` 設定：

- `GITEA_CLIENT_ID`、`GITEA_CLIENT_SECRET`：Gitea OAuth 應用憑證（缺少時 `docker compose` 會直接報錯）
- `WEBNOTE_TOKEN_KEY`：Token 加密金鑰（64 個十六進位字元；上線後不可更改）
- `WEBNOTE_ONLYOFFICE_JWT_SECRET`：Office 線上編輯的 JWT 密鑰（需與共用 onlyoffice-lite 的 `ONLYOFFICE_JWT_SECRET` 相同）
- `WEBNOTE_AUTH_PUBLIC_BASE_URL`：對外網址（區網階段例 `http://<NAS-IP>:8080`；上網域後改 `https://note.example.com`），OAuth 回呼網址會用它組裝
- `WEBNOTE_HOST_VAULT_PATH`：宿主機筆記庫路徑（NAS 例 `/volume1/homes/<使用者>/<筆記庫>`；未設定時預設專案下的 `./vault`）
- `WEBNOTE_HOST_PORT`：Web 服務對外埠（預設 `8080`）
- 選填：`WEBNOTE_MAX_USER_DISK_MB`（預設 3072）

容器內路徑（`/vault`、`/app/data/...`）由環境變數指定，優先於 `config.yaml` 中的宿主機路徑。注意 `./data` 會綁定到容器 `/app/data`，若本機已有 exe 在使用同一個 `data/` 目錄，請先停止它再啟動容器（也會占用 8080）：

```bash
docker compose up -d --build
```

啟動後到 `http://<NAS-IP>:8080/login/admin`（首次 `admin` / `admin`）修改密碼，並在「系統設置」設定 `Public Base URL` 與 OAuth Provider。

## Office 文件線上編輯（web 部署，docx / xlsx / pptx）

web 部署使用外部共用的精簡版文件服務 **onlyoffice-lite**（與官方 Document Server API 相容，單一容器、記憶體 session、不需資料庫）。`docker-compose.yml` 已改為連接外部的 `onlyoffice-net` 網路，不再內建 `onlyoffice/documentserver` 服務。

啟動步驟（只需一次）：

1. 在 `onlyoffice-lite` 專案目錄建立 `.env`（設定 `ONLYOFFICE_JWT_SECRET`）並執行 `docker compose up -d --build`，它會建立固定名稱的 `onlyoffice-net` 網路與 `onlyoffice-lite` 容器。
2. 在本專案的 `.env` 設定相同的 `WEBNOTE_ONLYOFFICE_JWT_SECRET`，再執行 `docker compose up -d --build`。網路上以 `http://onlyoffice-lite` 連到該服務、以 `http://webnote:8080` 回呼本服務。

附件為 `docx` / `xlsx` / `pptx` 時，點擊即可在網頁內編輯；關閉編輯視窗後約數秒自動寫回附件。`doc` / `xls` / `ppt` 僅提供檢視。

- 下載與 callback 網址都以簽章 token 綁定「使用者 + 工作區 + 筆記 + 附件」，跨使用者與跨工作區皆無法存取；`_private` 私密筆記需先解鎖才會發出編輯設定。
- 開啟後若外部來源改寫了同一個附件，回存時會另存為 `檔名 (衝突 時間).docx`，不覆蓋原檔。
- 未設定 `onlyoffice.enabled` 時，點 Office 附件會提示下載改用本機程式開啟（見下一節）。

## 桌面版開啟 Office 附件（不需要 ONLYOFFICE Document Server）

桌面版的附件就在本機磁碟上，因此**不需要**架 Document Server、不需要 Docker、不需要 JWT：
點擊 `docx` / `xlsx` / `pptx` 附件時，列出這台電腦可用的程式，由你選一個開啟。

- 第一個選項是「系統預設程式」，由 Windows／macOS 的檔案關聯決定，裝了什麼就用什麼。
- 第二個選項（Windows）是「**Windows 開啟方式…**」：直接叫出 Shell 原生的「挑選應用程式」對話框（`OpenAs_RunDLL`）。它會列出所有註冊為可開啟該副檔名的程式（含 Store／UWP 應用，這是掃註冊表看不到的），而且有「始終使用此應用程式」——勾一次就把預設關聯設定好，之後連檔案總管雙擊都用同一個程式。
- 其餘是偵測到並可指定使用的程式：Microsoft Office（Word／PowerPoint／Excel）、WPS Office、LibreOffice、ONLYOFFICE Desktop Editors、Chrome、Edge。
- 編輯後直接存回同一個檔案；桌面版的 fsnotify 監看會自動重建索引，附件大小／時間也會更新。
- 可在開啟視窗勾選「記住這個選擇」，或在「設定 → Office 文件開啟方式」清除偏好。
- 若這台電腦尚未指定該副檔名的預設程式，UI 會標示並自動預選偵測到的桌面程式，避免只跳出 Windows 的「挑選應用程式」。

各平台的程式偵測方式：

| 平台 | 偵測 | 啟動 |
|---|---|---|
| Windows | 登錄檔 `App Paths` + 常見安裝路徑 + `assoc` 預設關聯 | `ShellExecute`（`rundll32 url.dll,FileProtocolHandler`）／指定程式直接執行 |
| macOS | 掃描 `/Applications` 下的常見 App | `open -a <App>` |
| Linux | `gio mime <mime>` 列出桌面環境實際註冊的處理程式，再解析 `.desktop` 的 `Name` | `gio launch <.desktop 路徑>`（正確處理 Flatpak／Snap 與 `%U` 欄位碼）；`gio` 缺席時退回 PATH 探測 |

實作說明（安全性）：

- 端點 `GET /api/v1/office/openers`、`POST /api/v1/office/open` 只開放桌面單機模式（`requireDesktop`），web／NAS 部署一律回 404。
- 路徑一律先經 `VaultService.ResolveAssetAbsPath`，沿用既有的目錄穿越與 `_private` 鎖檢查；後端只接受「已存在於筆記庫內的檔案」才交給啟動器。
- 不修改瀏覽器設定、不安裝任何擴充功能；只用 `ShellExecute`（Windows）／`open`（macOS）／`xdg-open`（Linux）啟動。
- 分享／唯讀情境不開放外部程式開啟（會繞過權限），仍走 ONLYOFFICE 唯讀或下載。

## Code signing policy

Free code signing provided by [SignPath.io](https://about.signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- Committers and reviewers: [hhz-168](https://github.com/hhz-168)
- Approvers: [hhz-168](https://github.com/hhz-168)
- Only Windows artifacts built by GitHub Actions from tagged releases of this public repository are submitted for signing; locally built binaries are never signed.
- Privacy: This program will not transfer any information to other networked systems unless specifically requested by the user or the person installing or operating it. GitNoteA only connects to the Git hosting service (GitHub/GitLab/Gitea) and document service that the user configures.
