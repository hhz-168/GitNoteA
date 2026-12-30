# GitNoteA

**English** | [繁體中文](README.zh-TW.md)

<p align="center"><img src="website/icon.png" alt="GitNoteA logo" width="180"></p>

<p>
  <a href="https://play.google.com/store/apps/details?id=com.houzin.webnote"><img alt="Get it on Google Play" height="48" src="https://play.google.com/intl/en_us/badges/static/images/badges/en_badge_web_generic.png"></a>
  <a href="https://apps.apple.com/app/id6847225872"><img alt="Download on the App Store" height="48" src="https://developer.apple.com/assets/elements/badges/download-on-the-app-store.svg"></a>
  <a href="https://github.com/hhz-168/GitNoteA/releases/latest"><img alt="Desktop downloads for Windows, macOS and Linux" height="48" src="https://img.shields.io/badge/Desktop-Windows%20%7C%20macOS%20%7C%20Linux-blue?style=for-the-badge"></a>
</p>

🌐 **Website**: https://hhz-168.github.io/GitNoteA/

![GitNoteA](assets/readme-mockup.png)

## Screenshots

| | |
|---|---|
| ![Write and find fast](assets/gitnotea-feature-1.png) | ![Plain Markdown with images](assets/gitnotea-feature-2.png) |
| ![Full-text search](assets/gitnotea-feature-3.png) | ![Themes, including dark](assets/gitnotea-feature-4.png) |

A Synology Note Station / Evernote-style three-pane web notes system, natively compatible with Obsidian Markdown vaults (`YAML Frontmatter` + relative `attachments/` paths), supporting both:

1. **Single-user Local mode**: mount a local Obsidian vault directly, coexisting in real time with local tools via `fsnotify` + `SSE`.
2. **Multi-user Git + OAuth mode**: each user signs in with **GitHub / GitLab / Gitea (Forgejo)** OAuth and uses a repository under their own Git account as a private cloud notebook, with manual `Fetch / Pull / Commit / Push`.

## Architecture highlights

- **Backend (pure Go, no CGO)**: `Gin` + `Goldmark` + `YAML v3` (lossless custom Frontmatter) + `modernc.org/sqlite` **FTS5 `trigram` full-text search** + `fsnotify` (Local mode) + `SSE` (isolated per user).
- **Multi-tenant isolation**: `WorkspaceManager` keeps an independent Git working copy (web/multi-user: `<RootDir>/<user_id>/repos/<connection>/<repo>`; desktop single-user: `<local vault>/repos/<connection>/<repo>`) and an independent `index.db` per OAuth user. Idle SQLite handles and memory are reclaimed automatically without deleting working copies. All file access is protected against cross-workspace prefix collisions and symlink escapes.
- **Frontend (Vue 3 monorepo components)**:
  - `@webnote/shared-types`: shared DTOs and relative-path mapping utilities.
  - `@webnote/ui`: resizable three-pane layout, `FolderTree`, `NoteCardList`, attachment lightbox/PDF/code preview, `Ctrl+K` full-text search, private-zone settings and unlock dialog.
  - `@webnote/editor`: `TipTap v2` + `tiptap-markdown`, WYSIWYG/source switching, and paste-image-to-`attachments/` autosave.
- **Two layers of security**:
  - OAuth access/refresh tokens are encrypted with `AES-256-GCM` in `app.db`; they never enter JWTs, `.git/config`, or logs. Git operations run through the embedded pure-Go `go-git` engine; credentials are passed in memory via HTTP Auth only — never on the command line, and hooks/submodules are not enabled.
  - > **The private zone is currently disabled** (`private_zone.enabled=false`, code retained): `_private/` is just a regular folder — no PIN, no lock icon; private-note permissions are controlled on the Git server (Gitea/GitLab). Set `private_zone.enabled` to `true` to re-enable. The following describes behavior when enabled:
  - `_private/` private notes area: Local mode uses the config-file PIN; in OAuth multi-user mode each user sets a personal PIN on first use (hashed in the `users` table), and `privateToken` JWTs and `ONLYOFFICE` refs are bound to user and workspace IDs.

## Quick start (Windows single executable)

```powershell
# 1. Copy the config files and adjust settings (pure Local mode, or add OAuth providers)
Copy-Item config.example.yaml config.yaml
Copy-Item .env.example .env

# 2. Package frontend + backend into a single executable (dist\houzin-webnote.exe; for web/Docker deployment, not needed for daily development)
powershell -ExecutionPolicy Bypass -File .\scripts\build.ps1

# 3. Start the server (cwd must be the project root; open http://localhost:8080)
powershell -ExecutionPolicy Bypass -File .\scripts\run.ps1
# Or manually: run .\dist\houzin-webnote.exe from the project root (do not launch it from inside dist\)
```

> Note: the exe reads `.env`, `config.yaml`, and `data/` relative to the cwd; launching from `dist\` reads an empty DB and misses `.env`. `scripts\run.ps1` stops the old process first, then starts from the root. Git sync is embedded via the pure-Go `go-git` engine (buildable with `CGO_ENABLED=0`), so **no system `git` is required**; desktop and mobile share the same engine. Workspaces are standard Git repositories, so the `git` CLI can still inspect or rescue them when needed.

## Desktop app (Tauri v2)

The Go backend runs as a sidecar; the Rust shell manages the window and process lifecycle. The frontend loads from the WebView, with the API base injected by the host before page load (`window.__WEBNOTE_API_BASE__`).

```powershell
# Daily development: always use dev mode (builds the sidecar, starts Vite + Tauri dev, and a Go hot-reload watcher)
powershell -ExecutionPolicy Bypass -File .\scripts\dev-desktop.ps1
```

```bash
# macOS / Linux (including WSL2 + WSLg): same bash script
bash scripts/dev-desktop.sh
```

- macOS needs Xcode Command Line Tools (WebKit is provided by the system) and the Rust toolchain; the script builds the sidecar for `darwin-arm64`/`darwin-amd64` automatically. Data and keys follow macOS conventions: `~/Library/Application Support/com.houzin.webnote` and Keychain.

> ### Development principles (important)
>
> - **Always develop in dev mode**: leave `scripts\dev-desktop.ps1` running and just edit and save. Vue/TS/styles apply instantly via Vite HMR; Go changes are rebuilt by the watcher, which restarts the sidecar and reloads the page. **No rebuild, no app restart.**
> - **Do not build installers proactively**: unless explicitly asked to "build the installer", do not run `scripts\build-desktop.ps1` / `scripts\build-desktop.mjs` or produce NSIS / MSI / portable zip packages.
> - In release builds the frontend is embedded into the sidecar via `go:embed`, so code changes require recompiling — which is why daily work does not use the release build.

Before starting, the script stops existing desktop instances and stale Vite processes on port 5173 to avoid single-instance or port conflicts. To run it in the background:

```powershell
Start-Process powershell -ArgumentList '-ExecutionPolicy','Bypass','-File','scripts\dev-desktop.ps1' -WorkingDirectory <repo-root> -WindowStyle Minimized
```

### Hot reload scope

| What changed | Restart needed? | Speed |
| --- | --- | --- |
| Vue/TS/styles (`web/`) | No, Vite HMR | Almost instant |
| Go backend (`internal/`, `cmd/`, `pkg/`, `go.mod`/`go.sum`) | No, watcher rebuilds the sidecar, shell restarts it and reloads the page (port changes) | ~3–5 s |
| Rust shell (`src-tauri/`), `tauri.conf.json` | Yes, Tauri recompiles and restarts the app | Incremental 10–30 s; clean build several minutes |

- Vite binds `127.0.0.1:5173` (so WebView2 can reach it over IPv4) with `strictPort` (fails if the port is taken instead of silently loading the wrong page).
- The Go hot-reload target is `src-tauri/target/debug/dev-sidecar/`, deliberately outside the cargo-watched `binaries/`; overwriting in place inside `binaries/` triggers `tauri dev` rebuilds and crashes on Windows when the file is momentarily missing.
- **Daily frontend/backend work needs no app restart**: leave dev running, edit, save, and let HMR/the watcher catch up.

### Slow first start? (first time only)

The first run compiles the whole Rust dependency tree plus the Go sidecar and may take 3–5 minutes; afterwards, with the `src-tauri/target/` cache, warm starts show the window within ~15 seconds. To keep it fast:

- **Do not `cargo clean`** and do not treat `src-tauri/target/` as garbage (currently ~5–6 GB — the price of speed).
- When only changing Go, do not touch `src-tauri/`; any Rust change triggers a rebuild.
- **Keep desktop dev running during daily debugging**: Vue/Go changes apply automatically (see table above); restarting only adds sidecar rebuild and ~15 s startup.
- For frontend-only work that does not need workspace login (login page, shared reading page), you can run a standalone Go server with `go run ./cmd/server` (default 8080), then `pnpm --filter @webnote/web dev` and open `http://localhost:5173` (the `/api` proxy in `vite.config` already points to 8080). The workspace itself (paste images, note editing) needs OAuth + workspace in web mode, so desktop dev is usually faster in practice.

### Desktop behavior (single-user mode)

- **A Git notebook is required to enter the workspace**: not connected → stays on "Git connection / authorization"; connected but no repo selected → stays on "Select notebook" (clone or create). There is no "local notes" entry point.
- **Git copy location**: all Git copies live under `repos/` inside the "Git copy location" folder (changeable in Settings). Changing the location **moves everything** and rebuilds the index; Git authorization is unaffected. Progress is shown and other settings are locked during the move.
- **Sharing becomes PDF export**: the desktop app does not talk to the git-note service (web). "Share" on a note exports a PDF — the note HTML is written to a temp file and opened in the system browser for printing, where the user picks "Save as PDF" (in-app JS printing would hang WebView2). Folder share buttons are hidden. Web sharing is unaffected.
  **On mobile (Android) the same button uses system printing**: the HTML goes to `PrintManager` (`GitNoteAFiles.printPdf`), producing a vector PDF (selectable text, system fonts). It no longer calls `open_print_page` — Tauri opener's `open_path` on Android passes a string and fails deserialization, verified in practice.
- **Settings page (`/settings`)**: Git account, Git copy location (including open in file manager), search index rebuild, local service restart. Git authorization management is consolidated here and under "Manage Git authorization" on the repo picker.
  **Mobile keeps only Git account and search index**: the vault is fixed in the app-private directory (`filesDir/vault`), with no folder picker, no file manager, and an in-process backend that cannot restart, so the "Git copy location", "Office attachment opener", and "local service" sections are hidden on mobile (`v-if="!mobile"`).

Prerequisites:

- Rust toolchain: `winget install --id Rustlang.Rustup -e` (macOS/Linux: [rustup.rs](https://rustup.rs)).
- Windows needs Visual Studio **C++ build tools** (MSVC linker) and WebView2 (built into Windows 10/11).

Data and log locations (determined by Tauri `bundle.identifier = "com.houzin.webnote"`):

- Windows: `%APPDATA%\com.houzin.webnote`, logs at `%LOCALAPPDATA%\com.houzin.webnote\logs\sidecar.log`
- macOS: `~/Library/Application Support/com.houzin.webnote`, logs at `~/Library/Logs/com.houzin.webnote`
- Linux: `$XDG_DATA_HOME/com.houzin.webnote`, logs at `$XDG_DATA_HOME/com.houzin.webnote/logs`

The desktop app starts with `--standalone`: no WebNote account needed, identity is fixed as `local`, and remote Git uses a PAT directly. Closing the window closes the sidecar's stdin to trigger graceful shutdown (SQLite WAL checkpoints); it is force-killed only if it has not exited within 5 seconds.

## Admin and OAuth system settings

- **System admin**: initial credentials are **`admin` / `admin`** (unaffected by `password_login_enabled: false`). Change them under **System settings**; once customized, the DB is authoritative (bcrypt) and the old password stops working immediately.
- After signing in at `/login/admin`, open **System settings** (`/admin/settings`) to change admin credentials, `public_base_url`, and add/edit GitHub/GitLab/Gitea providers; **changes take effect immediately, no restart**.
- Admin credentials, `public_base_url`, and provider settings persist in `app.db` first (secrets AES-encrypted; the API **never returns plaintext passwords/secrets**). `auth.providers[]` in `config.yaml` is only **auto-imported once when the DB has no settings yet**; Docker mounts the yaml `:ro` and never writes back.
- Extra admins can be listed in `auth.admins` (local account names or OAuth login/remote_user_id). `WEBNOTE_TOKEN_KEY` must be set.

## Configuring OAuth providers (GitHub / GitLab / Gitea / Forgejo)

Prefer the Admin UI. For first-time yaml import, the redirect/callback URI format is:

```text
<auth.public_base_url>/api/v1/auth/oauth/<provider_id>/callback
```

For example, with `public_base_url: "https://note.company.com"` and provider id `company-gitea`, the callback is:
`https://note.company.com/api/v1/auth/oauth/company-gitea/callback`

### 1. GitHub (OAuth App)
1. Go to **GitHub → Settings → Developer settings → OAuth Apps → New OAuth App**.
2. Set `Authorization callback URL` to `https://your-domain/api/v1/auth/oauth/github/callback` (the `<provider_id>` must match the `id` in settings).
3. Get the `Client ID` and `Client Secret`, then add them in the Admin UI or yaml for first import.
4. **Login allow rules**: `allow` can be `any` (allow everyone) or `{ users: [...] }` whitelist. **`allow: any` is the recommended default (including github.com)**; adjust in the Admin UI. For public deployments, switch to a whitelist or intranet-only access.

### 2. GitLab (self-hosted or gitlab.com)
1. Go to **User Settings / Admin Area → Applications → Add new application**.
2. Set `Redirect URI` to `https://your-domain/api/v1/auth/oauth/<provider_id>/callback`.
3. Check the **`api`** scope (read/write repositories and create private repositories), and keep Confidential on.
4. For intranet HTTPS with a self-signed certificate, set `ca_file` in settings; depending on container network topology, set `base_url` (for browsers) and `internal_url` (for the backend Git engine) separately.

### 3. Gitea / Forgejo (self-hosted)
1. Go to **User Settings → Applications → Manage OAuth2 Applications → Create a new OAuth2 application**.
2. Set the redirect URI to `https://your-domain/api/v1/auth/oauth/<provider_id>/callback`.
3. Get the Client ID / Client Secret and add them in the Admin UI or yaml for first import.

## Switching Git platforms / company instances

When the company moves Gitea/GitLab hosts or switches Git platforms, **prefer the Admin UI** (admin login → System settings) to add or edit providers; changes hot-reload and usually need **no restart**. On an empty database, `auth.providers[]` in `config.yaml` can do the first import (see `config.example.yaml` for fields).

### Steps

1. **Register an OAuth app on the target platform**
   Redirect/callback URI:
   ```text
   <auth.public_base_url>/api/v1/auth/oauth/<provider_id>/callback
   ```
   For GitLab, check the **`api`** scope. `provider_id` must match the `id` in settings.

2. **Add/edit the provider in the Admin UI (or yaml first import)**
   - `type`: `gitea` | `gitlab` | `github`
   - `base_url`: for browser redirects; containers/intranets may also set `internal_url` for the backend Git engine
   - `client_id` / `client_secret`: leaving the secret empty when editing keeps the original value
   - `allow`: `any` or whitelist; a company Gitea can usually use `any`

3. **Apply per scenario**
   - **Another company Gitea**: change `base_url` (and optional `internal_url`) plus new OAuth credentials. If you also change `id`, the system treats it as a **brand-new identity** (see notes below).
   - **Switching to GitLab**: `type: gitlab`, same redirect URI format, scope `api`.
   - **Multiple providers side by side** (including several of the same type): add multiple entries; the login page shows one button per provider.

4. **Apply**
   - Admin UI: effective immediately on save
   - Yaml-only first import / disaster recovery: clear the corresponding DB settings or start with a fresh `app.db`; Docker yaml can stay `:ro`

### Notes

- **User identity** is keyed by `(provider_id, remote_user_id)`. Changing `provider_id` or switching to another remote account means a new user; old workspaces do not migrate automatically.
- **Old clones do not migrate automatically**: after switching platforms, sign in again and select/clone repositories; old working copies under `data/users/...` stay on disk and are neither moved nor deleted.
- **`WEBNOTE_TOKEN_KEY`**: the encryption key for OAuth tokens and admin provider secrets; keep it stable in deployment and do not rotate it casually (existing ciphertext becomes undecryptable).
- **Private zone** (`private_zone`) is disabled by default; control private-note permissions on the Git server.
- **Known limitation**: first run still bootstraps `admin` / `admin` (change it in System settings ASAP); single-instance hot reload is assumed.

## Manual Git sync principles (no automatic commit/push)

- Editing, adding, deleting, or moving notes only writes to the user's local working copy and SQLite index; it **never** creates a Git commit or pushes automatically.
- Click the Git repository button in the top toolbar to open the sync panel and manually run **Fetch**, **Pull**, **Commit** (enter a message), and **Push**.
- If remote and local diverge and conflict, Pull merges keep the remote version and save the local conflicting content as `filename (conflict <time>).md` — never silently overwritten. Rejected pushes are never force-pushed; Pull and integrate first.

### Git engine and known limitations

Git operations run through the embedded pure-Go `go-git` (v5.19.4); **no system `git` is needed**. Workspaces are standard Git repositories and can be inspected or rescued with the `git` CLI.

Currently **not supported**: Git LFS, submodules, SSH transport (http/https only), rebase, Git hooks, `sha256` object format, and `reftable` ref storage. Detecting LFS/sha256/reftable returns `UNSUPPORTED_REPO` from the API without damaging the existing workspace.

go-git has no reflog; before Pull it creates `refs/webnote/backup/<time>-pre-pull-ff|pre-pull-merge` (keeping the latest 20), recoverable via `git show <ref>` or `git reset`.

## Docker / Synology NAS deployment

Key points for deploying the web service with Docker Compose (adjust NAS paths, OAuth callbacks, etc. per environment).

The Dockerfile runtime image preloads only `ca-certificates` and `tzdata` and **no longer installs `git`** (Git capability is embedded in the executable). The frontend is embedded into `cmd/server` via `go:embed` at build time, so only one service port needs to be exposed (default `8080`). On ARM NAS hardware (`uname -m` = `aarch64`), adjust `GOARCH` in the Dockerfile yourself.

`docker-compose.yml` mounts the host `./config.yaml` read-only at container `/app/config.yaml` (**the file must exist first**; copy it from `config.example.yaml`). There is no `.env` inside the container; `${VAR}` in `config.yaml` comes from compose `environment`, so set these in the host `.env`:

- `GITEA_CLIENT_ID`, `GITEA_CLIENT_SECRET`: Gitea OAuth app credentials (`docker compose` errors out if missing)
- `WEBNOTE_TOKEN_KEY`: token encryption key (64 hex characters; must not change after going live)
- `WEBNOTE_ONLYOFFICE_JWT_SECRET`: JWT secret for Office online editing (must match the shared onlyoffice-lite `ONLYOFFICE_JWT_SECRET`)
- `WEBNOTE_AUTH_PUBLIC_BASE_URL`: public URL (e.g. `http://<NAS-IP>:8080` on LAN; `https://note.example.com` once on a domain); OAuth callbacks are built from it
- `WEBNOTE_HOST_VAULT_PATH`: host vault path (NAS example `/volume1/homes/<user>/<vault>`; defaults to `./vault` under the project)
- `WEBNOTE_HOST_PORT`: web service host port (default `8080`)
- Optional: `WEBNOTE_MAX_USER_DISK_MB` (default 3072)

Container paths (`/vault`, `/app/data/...`) come from environment variables and take precedence over host paths in `config.yaml`. Note `./data` binds to container `/app/data`; if a local exe is using the same `data/` directory, stop it before starting the container (it also occupies 8080):

```bash
docker compose up -d --build
```

Then open `http://<NAS-IP>:8080/login/admin` (first run `admin` / `admin`) to change the password and set `Public Base URL` and OAuth providers under System settings.

## Office document online editing (web deployment, docx / xlsx / pptx)

The web deployment uses an external shared lightweight document service, **onlyoffice-lite** (API-compatible with the official Document Server, single container, in-memory sessions, no database). `docker-compose.yml` connects to the external `onlyoffice-net` network and no longer bundles `onlyoffice/documentserver`.

One-time setup:

1. In the `onlyoffice-lite` project directory, create `.env` (set `ONLYOFFICE_JWT_SECRET`) and run `docker compose up -d --build`; it creates the fixed `onlyoffice-net` network and the `onlyoffice-lite` container.
2. Set the same `WEBNOTE_ONLYOFFICE_JWT_SECRET` in this project's `.env`, then run `docker compose up -d --build`. Inside the network, reach the service at `http://onlyoffice-lite` and call back to this service at `http://webnote:8080`.

`docx` / `xlsx` / `pptx` attachments can be edited in the browser; closing the editor writes back to the attachment within a few seconds. `doc` / `xls` / `ppt` are view-only.

- Download and callback URLs are bound by signed tokens to "user + workspace + note + attachment" and cannot be accessed cross-user or cross-workspace; `_private` notes must be unlocked before an editing config is issued.
- If an external source modified the same attachment in the meantime, saving creates `filename (conflict <time>).docx` instead of overwriting.
- Without `onlyoffice.enabled`, clicking an Office attachment prompts to download and open locally (see next section).

## Opening Office attachments on desktop (no ONLYOFFICE Document Server needed)

On desktop, attachments are already on the local disk, so **no** Document Server, Docker, or JWT is needed:
clicking a `docx` / `xlsx` / `pptx` attachment lists the programs available on this computer and lets you pick one.

- The first option is the "system default program", decided by Windows/macOS file associations.
- The second option (Windows) is "**Windows Open with…**": the native Shell app-picker dialog (`OpenAs_RunDLL`). It lists every registered handler for the extension (including Store/UWP apps, which registry scans miss) and offers "Always use this app" — check it once and File Explorer double-clicks follow suit.
- The rest are detected, explicitly selectable programs: Microsoft Office (Word/PowerPoint/Excel), WPS Office, LibreOffice, ONLYOFFICE Desktop Editors, Chrome, Edge.
- After editing, the file is saved in place; desktop fsnotify rebuilds the index and the attachment size/time update automatically.
- Check "remember this choice" in the picker, or clear the preference under Settings → Office attachment opener.
- If no default program is set for the extension yet, the UI marks this and preselects a detected desktop program instead of showing only the Windows picker.

Program detection per platform:

| Platform | Detection | Launch |
|---|---|---|
| Windows | Registry `App Paths` + common install paths + `assoc` default association | `ShellExecute` (`rundll32 url.dll,FileProtocolHandler`) / direct exe launch |
| macOS | Scan common apps under `/Applications` | `open -a <App>` |
| Linux | `gio mime <mime>` for handlers actually registered with the desktop environment, then parse `.desktop` `Name` | `gio launch <.desktop path>` (handles Flatpak/Snap and `%U` field codes); falls back to PATH probing without `gio` |

Implementation notes (security):

- `GET /api/v1/office/openers` and `POST /api/v1/office/open` are desktop single-user mode only (`requireDesktop`); web/NAS deployments always return 404.
- Paths go through `VaultService.ResolveAssetAbsPath`, reusing directory-traversal and `_private` lock checks; the backend only accepts files that already exist inside the vault.
- System settings are never modified and no extensions are installed; launching uses only `ShellExecute` (Windows), `open` (macOS), or `xdg-open` (Linux).
- Share/read-only contexts do not offer external-program opening (it would bypass permissions); they still use ONLYOFFICE read-only or download.

## License

[MIT](LICENSE)

## Code signing policy

Free code signing provided by [SignPath.io](https://about.signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- Committers and reviewers: [hhz-168](https://github.com/hhz-168)
- Approvers: [hhz-168](https://github.com/hhz-168)
- Only Windows artifacts built by GitHub Actions from tagged releases of this public repository are submitted for signing; locally built binaries are never signed.
- Privacy: This program will not transfer any information to other networked systems unless specifically requested by the user or the person installing or operating it. GitNoteA only connects to the Git hosting service (GitHub/GitLab/Gitea) and document service that the user configures.

> **Windows note:** Windows installers are not code-signed yet, so SmartScreen may show a warning on first run. Click **More info → Run anyway** to continue. macOS builds are signed and notarized.
