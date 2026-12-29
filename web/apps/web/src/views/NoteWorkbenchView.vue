<script setup lang="ts">
import { ref, computed, h, onMounted, onBeforeUnmount, watch, nextTick } from 'vue'
import { useRouter } from 'vue-router'
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/vue-query'
import { refDebounced, useEventListener } from '@vueuse/core'
import { useDialog, useMessage, NDropdown, type DropdownOption } from 'naive-ui'
import { THEMES, themeLabel, type ThemeId } from '@/theme/themes'
import {
  ThreePaneLayout,
  FolderTree,
  NoteCardList,
  AttachmentPreviewModal,
  CommandPalette,
  PrivateUnlockModal
} from '@webnote/ui'
import type { AttachmentInfo, NotebookNode, NoteDetail, NoteSummary, SearchHit, TrashItem } from '@webnote/shared-types'
import { webnoteApi } from '@/api/client'
import { isMobileApp, isNative } from '@/platform'
import { downloadAttachment, openAttachmentInSystemApp } from '@/native-actions'
import { createShareSource, type ShareSession } from '@/api/shareSource'
import { t } from '@/i18n'
import { useSessionStore } from '@/stores/session'
import { APP_DOWNLOAD_URLS, type AppDownloadId } from '@/updates'
import { appPlatform } from '@/app-info'
import { useLogout } from '@/composables/useLogout'
import {
  consumeDoubleBackToExit,
  pressEscape,
  pushAndroidBackHandler
} from '@/composables/useAndroidBack'
import { useShareWorkspaceStore, useWorkspaceStore } from '@/stores/workspace'
import NoteDetailPane from '@/components/NoteDetailPane.vue'
import { buildCopiedImageRepresentations, copyImageToClipboard } from '@webnote/editor'
import OfficeEditorModal from '@/components/OfficeEditorModal.vue'
import OfficeOpenModal from '@/components/OfficeOpenModal.vue'
import ShareModal from '@/components/ShareModal.vue'
import TrashList from '@/components/TrashList.vue'
import GitSyncPanel from '@/components/GitSyncPanel.vue'
import WorkspaceSwitcher from '@/components/WorkspaceSwitcher.vue'
import SyncPreviewModal from '@/components/SyncPreviewModal.vue'
import NoteDiffModal from '@/components/NoteDiffModal.vue'
import type { ShareTargetType } from '@webnote/shared-types'
import BrandMark from '@/components/BrandMark.vue'
import {
  Apple,
  ArrowLeft,
  ExternalLink,
  KeyRound,
  Lock,
  LogOut,
  Menu,
  Monitor,
  MoreHorizontal,
  Palette,
  PanelLeftClose,
  PanelLeftOpen,
  Play,
  RefreshCw,
  Search,
  ShieldCheck,
  User,
} from 'lucide-vue-next'

const props = defineProps<{
  /** 分享閱讀：同一套工作台，資料改走分享通道且全部唯讀 */
  share?: ShareSession
}>()

const session = useSessionStore()
// share 由路由決定且元件以 share key 重新掛載，這裡只在 setup 取一次
const shareSrc = props.share ? createShareSource(props.share) : null
const shareMode = Boolean(shareSrc)
const ws = shareMode ? useShareWorkspaceStore() : useWorkspaceStore()
if (shareMode) ws.resetForWorkspaceSwitch()
const router = useRouter()
const queryClient = useQueryClient()
const message = useMessage()
const dialog = useDialog()

// 主題選單：色塊＋名稱，目前使用中的主題前面打勾。
// hover 立刻預覽（只套畫面、不持久化）；移出選單、關閉選單（含 Esc／點外面）
// 都還原成已確認的主題；點選才由 session.setTheme 正式生效並寫入設定。
let themeMenuEl: HTMLElement | null = null
function restoreThemePreview() {
  session.previewTheme(null)
}
function onThemeMenuShow(show: boolean) {
  if (!show) {
    restoreThemePreview()
    themeMenuEl?.removeEventListener('mouseleave', restoreThemePreview)
    themeMenuEl = null
    return
  }
  // 選單是 teleport 到 body 的浮層，開啟後才抓得到容器來掛 mouseleave 還原。
  nextTick(() => {
    const menus = document.querySelectorAll<HTMLElement>('.n-dropdown-menu')
    themeMenuEl = menus[menus.length - 1] ?? null
    themeMenuEl?.addEventListener('mouseleave', restoreThemePreview)
  })
}
const themeOptions = computed(() =>
  THEMES.map((theme) => ({
    key: theme.id,
    props: {
      onMouseenter: () => session.previewTheme(theme.id)
    },
    label: () =>
      h('span', { style: 'display:inline-flex;align-items:center;gap:8px;' }, [
        h('span', {
          style: `width:14px;height:14px;border-radius:4px;flex-shrink:0;background:${theme.swatch};border:1px solid rgba(128,128,128,0.45);`
        }),
        h('span', `${theme.id === session.themeId ? '✓ ' : ''}${themeLabel(theme.id)}`)
      ])
  }))
)

// 全域搜尋 Command Palette 狀態
// searchOrigin 決定面板錨點與是否限定目前清單分類（desktop-global / mobile-global / list）
const showSearchModal = ref(false)
const searchOrigin = ref<'desktop-global' | 'mobile-global' | 'list'>('desktop-global')
const searchQuery = ref('')
const activeSearchQuery = computed(() => (searchOrigin.value === 'list' ? ws.filterText : searchQuery.value))
const debouncedActiveSearchQuery = refDebounced(activeSearchQuery, 200)

// 私密區解鎖互動狀態
const pendingPrivateAction = ref<(() => void) | null>(null)
const unlockLoading = ref(false)
const unlockError = ref('')

// Git 同步：一鍵預覽（主路徑）+ 進階分步面板
const showSyncPreview = ref(false)
const showGitSyncPanel = ref(false)

/**
 * Git 同步 UI 只在「真的掛著 Git 工作區」時啟用。
 *
 * 桌面單機版沒有 Git 庫時仍可用本機筆記庫（session.hasWorkspace=true、workspace=null），
 * 此時不可打 /workspace/status，否則 409 WORKSPACE_NOT_SELECTED 會把使用者踢回選庫頁。
 */
const isOAuthGitMode = computed(
  () =>
    !shareMode &&
    session.gitMode &&
    session.hasWorkspace &&
    Boolean(session.workspace) &&
    !session.workspace?.localOnly
)

const isLocalNotebook = computed(() => !shareMode && Boolean(session.workspace?.localOnly))

function onSyncClick() {
  if (!isLocalNotebook.value) {
    showSyncPreview.value = true
    return
  }
  if (!session.localConnected) {
    dialog.warning({
      title: t('wb.sync.localNeedAuthTitle'),
      content: t('wb.sync.localNeedAuthBody'),
      positiveText: t('wb.sync.localNeedAuthOk'),
      negativeText: t('common.cancel'),
      onPositiveClick: () => {
        const query: Record<string, string> = { from: 'sync-local' }
        if (session.workspace?.id) query.localCopy = session.workspace.id
        void router.push({ name: 'setup', query })
      }
    })
    return
  }
  dialog.warning({
    title: t('wb.sync.localNeedRemoteTitle'),
    content: t('wb.sync.localNeedRemoteBody'),
    positiveText: t('wb.sync.localNeedRemoteOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => {
      const query: Record<string, string> = { tab: 'remote', create: '1', publish: '1' }
      if (session.workspace?.id) query.localCopy = session.workspace.id
      void router.push({ path: '/workspace/select', query })
    }
  })
}

const workspaceKey = computed(() => {
  if (props.share) return `share:${props.share.kind}:${props.share.key}`
  if (session.gitMode) {
    return session.workspace?.id || session.workspace?.repoFullName || session.userId || 'oauth'
  }
  return 'local'
})

const gitStatusQuery = useQuery({
  queryKey: computed(() => ['gitStatus', session.userId, workspaceKey.value]),
  queryFn: () => webnoteApi.getWorkspaceStatus(),
  enabled: isOAuthGitMode
})

/** 頂欄同步狀態摘要：`3 未提交 · 落後 1` / `已同步` */
const gitSyncSummary = computed(() => {
  const st = gitStatusQuery.data.value
  if (!st) return ''
  const parts: string[] = []
  const dirty = st.changedFiles?.length ?? 0
  if (dirty > 0) parts.push(t('wb.sync.dirty', { count: dirty }))
  if (st.behind > 0) parts.push(t('wb.sync.behind', { count: st.behind }))
  if (st.ahead > 0) parts.push(t('wb.sync.ahead', { count: st.ahead }))
  if (parts.length === 0 && !st.dirty) return t('wb.sync.synced')
  return parts.join(' · ')
})

/** 未提交的 .md 筆記路徑（左側「未同步」與詳情 Diff／還原用） */
const unsyncedNotePaths = computed(() => {
  const files = gitStatusQuery.data.value?.changedFiles ?? []
  const set = new Set<string>()
  for (const f of files) {
    const p = f.path.replace(/\\/g, '/')
    if (!p.toLowerCase().endsWith('.md')) continue
    if (p.startsWith('.trash/') || p.includes('/.trash/')) continue
    set.add(p)
  }
  return set
})
const unsyncedCount = computed(() => unsyncedNotePaths.value.size)
const selectedNoteUnsynced = computed(() =>
  Boolean(ws.selectedNotePath && unsyncedNotePaths.value.has(ws.selectedNotePath))
)

const showNoteDiff = ref(false)
const noteDiffPath = ref('')

const privateWarningText = computed(() => {
  // 私密區停用時不顯示 _private 相關警告文字（可見性警告由 GitSyncPanel / 選庫畫面負責）
  if (!session.privateZoneEnabled) return ''
  if (session.gitMode && session.workspace && !session.workspace.isPrivate) {
    const v = session.workspace.visibility
    if (v === 'internal') {
      return t('wb.privateWarning.internal')
    }
    if (v === 'public') {
      return t('wb.privateWarning.public')
    }
    return t('wb.privateWarning.other')
  }
  return ''
})

const showShareModal = ref(false)
const shareTargetType = ref<ShareTargetType>('note')
const shareTargetPath = ref('')

/** 中欄列表頭是否顯示「分享此目錄」按鈕（私密區／回收桶不可分享；桌面版不提供目錄分享） */
const canShareNotebook = computed(
  () =>
    !shareMode &&
    !isNative() &&
    Boolean(ws.selectedNotebook) &&
    !ws.selectedNotebook.startsWith('_private') &&
    !ws.trashPath
)

/** 右上角帳號名稱：本機筆記或尚未連上 Git 時顯示 local。 */
const accountLabel = computed(() => {
  if (session.workspace?.localOnly || (!session.localConnected && !session.avatar)) return 'local'
  return session.username || session.loginName || 'local'
})

const showAccountAvatar = computed(
  () => Boolean(session.avatar) && !session.workspace?.localOnly && accountLabel.value !== 'local'
)

/**
 * 「下載其他版本」選單區段：iOS／Android 商店頁與桌面版 GitHub Release。
 * 每列兩行（平台名＋去哪下載），右側外部連結圖示提示會離開 App；
 * 桌面版三個系統共用一個 Release 頁，不拆三列（安裝包檔名含版號，直連會失效）。
 */
function downloadMenuOptions(): DropdownOption[] {
  const item = (
    id: AppDownloadId,
    icon: typeof Apple,
    labelKey: 'wb.menu.downloadIos' | 'wb.menu.downloadAndroid' | 'wb.menu.downloadDesktop',
    sub: string
  ): DropdownOption => ({
    key: `download-${id}`,
    icon: () => h(icon, { class: 'w-4 h-4' }),
    label: () =>
      h('span', { style: 'display:flex;align-items:center;gap:16px;' }, [
        h('span', { style: 'display:flex;flex-direction:column;line-height:1.3;' }, [
          h('span', t(labelKey)),
          h('span', { style: 'font-size:11px;opacity:0.55;' }, sub)
        ]),
        h(ExternalLink, {
          class: 'w-3.5 h-3.5 shrink-0',
          style: 'opacity:0.45;margin-inline-start:auto;'
        })
      ])
  })
  // 依目前平台過濾：不顯示自己這台的版本；iOS 與 Android 也不互相顯示對方商店
  // （Apple 審查規範 2.3.10 禁止在 App 內出現其他行動平台／替代商店，Play 版同理避免）。
  // 結果：iOS／Android 只剩桌面版，桌面版剩 iOS＋Android，Web 三個都顯示。
  const platform = appPlatform()
  const items = [
    item('ios', Apple, 'wb.menu.downloadIos', 'App Store'),
    item('android', Play, 'wb.menu.downloadAndroid', 'Google Play'),
    item('desktop', Monitor, 'wb.menu.downloadDesktop', 'Windows · macOS · Linux · GitHub')
  ].filter((option) => {
    const id = String(option.key).slice('download-'.length)
    if (id === platform) return false
    if (platform === 'ios' && id === 'android') return false
    if (platform === 'android' && id === 'ios') return false
    return true
  })
  return [
    { type: 'divider', key: 'd-downloads' },
    {
      type: 'render',
      key: 'downloads-header',
      render: () =>
        h(
          'div',
          {
            style:
              'padding:6px 12px 2px;font-size:11px;font-weight:600;letter-spacing:0.04em;opacity:0.55;'
          },
          t('wb.menu.downloads')
        )
    },
    ...items
  ]
}

const userMenuOptions = computed(() => {
  const opts: DropdownOption[] = [{ key: 'switch-repo', label: t('wb.menu.switchRepo') }]
  if (session.authEnabled && session.isAdmin) {
    opts.push({ type: 'divider', key: 'd-admin' })
    opts.push({ key: 'admin-settings', label: t('wb.menu.adminSettings') })
  }
  // Web 與 Desktop 皆提供設定頁（重建索引、匯入筆記、語言等收進設定頁）。
  opts.push({ type: 'divider', key: 'd-settings' })
  opts.push({ key: 'settings', label: t('wb.menu.settings') })
  opts.push(...downloadMenuOptions())
  // 桌面單機版沒有 WebNote 帳號，登出只會掉回不存在的登入頁。
  if (session.authEnabled) {
    opts.push({ type: 'divider', key: 'd2' }, { key: 'logout', label: t('wb.menu.logout') })
  }
  return opts
})

/** Local 模式次要選單 */
const localMoreOptions = computed(() => {
  const opts: DropdownOption[] = []
  if (session.authEnabled && session.isAdmin) {
    opts.push({ key: 'admin-settings', label: t('wb.menu.adminSettings') })
  }
  opts.push({ key: 'settings', label: t('wb.menu.settings') })
  opts.push(...downloadMenuOptions())
  return opts
})

function invalidateGitStatus() {
  if (isOAuthGitMode.value) {
    void queryClient.invalidateQueries({ queryKey: ['gitStatus'] })
  }
}

// 新增筆記本對話框狀態
const showCreateNbModal = ref(false)
const newNotebookName = ref('')
// 非空表示在這個資料夾底下建立子資料夾
const newNotebookParent = ref('')
const notebookNameInput = ref<HTMLInputElement | null>(null)
/** 詳情欄實例：切換筆記時非阻塞 flush 未存草稿 */
const detailPaneRef = ref<{
  flushSaveIfDirty?: () => void
  flushSaveAndWait?: () => Promise<void>
  prepareForDiscard?: () => Promise<void>
  finishDiscard?: () => void
  cancelDiscard?: () => void
} | null>(null)

function openCreateNotebook(parent = '') {
  newNotebookParent.value = parent
  showCreateNbModal.value = true
}

watch(showCreateNbModal, async (open) => {
  if (!open) return
  newNotebookName.value = ''
  const active = document.activeElement
  if (active instanceof HTMLElement) active.blur()
  await nextTick()
  window.setTimeout(() => notebookNameInput.value?.focus(), 30)
})

function onCreateNotebookKeydown(event: KeyboardEvent) {
  event.stopPropagation()
  if (event.key === 'Escape') {
    event.preventDefault()
    showCreateNbModal.value = false
  }
}

// 重新命名筆記本對話框狀態
const showRenameNbModal = ref(false)
const renameNbTarget = ref<NotebookNode | null>(null)
const renameNbName = ref('')
const renameNbInput = ref<HTMLInputElement | null>(null)

function openRenameNotebook(node: NotebookNode) {
  renameNbTarget.value = node
  renameNbName.value = node.name
  showRenameNbModal.value = true
}

watch(showRenameNbModal, async (open) => {
  if (!open) return
  const active = document.activeElement
  if (active instanceof HTMLElement) active.blur()
  await nextTick()
  window.setTimeout(() => {
    renameNbInput.value?.focus()
    renameNbInput.value?.select()
  }, 30)
})

function onRenameNotebookKeydown(event: KeyboardEvent) {
  event.stopPropagation()
  if (event.key === 'Escape') {
    event.preventDefault()
    showRenameNbModal.value = false
  }
}

function remapNotebookPath(path: string, oldPath: string, newPath: string) {
  if (path === oldPath) return newPath
  if (path.startsWith(oldPath + '/')) return newPath + path.slice(oldPath.length)
  return path
}

async function submitRenameNotebook() {
  const target = renameNbTarget.value
  const name = renameNbName.value.trim()
  if (!target || !name) return
  if (name === target.name) {
    showRenameNbModal.value = false
    return
  }
  try {
    // 先將目前編輯中的未存草稿落盤，避免改名後重抓詳情覆蓋草稿
    await detailPaneRef.value?.flushSaveAndWait?.()
    const renamed = await webnoteApi.renameNotebook(target.path, name)
    showRenameNbModal.value = false
    // 同步目前選中的筆記本／筆記路徑，避免清單與詳情被清空
    if (ws.selectedNotebook) {
      ws.selectedNotebook = remapNotebookPath(ws.selectedNotebook, target.path, renamed.path)
    }
    if (ws.selectedNotePath) {
      ws.selectedNotePath = remapNotebookPath(ws.selectedNotePath, target.path, renamed.path)
    }
    await queryClient.invalidateQueries({ queryKey: ['notebooks'] })
    await queryClient.invalidateQueries({ queryKey: ['notes'] })
    await queryClient.invalidateQueries({ queryKey: ['tags'] })
    if (ws.selectedNotePath) {
      void queryClient.invalidateQueries({ queryKey: ['noteDetail', workspaceKey.value] })
    }
    invalidateGitStatus()
    message.success(t('wb.folderRenamed', { name }))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('wb.folderRenameFailed'))
  }
}

// 資料夾拖曳搬移只給桌面版：行動 App 與觸控為主的裝置容易在捲動側欄時誤拖
const notebookDraggable = computed(
  () => !shareMode && !session.isMobile && window.matchMedia?.('(pointer: fine)').matches !== false
)

async function handleMoveNotebook({ path, targetParent }: { path: string; targetParent: string }) {
  try {
    await detailPaneRef.value?.flushSaveAndWait?.()
    const moved = await webnoteApi.moveNotebook(path, targetParent)
    if (ws.selectedNotebook) {
      ws.selectedNotebook = remapNotebookPath(ws.selectedNotebook, path, moved.path)
    }
    if (ws.selectedNotePath) {
      ws.selectedNotePath = remapNotebookPath(ws.selectedNotePath, path, moved.path)
    }
    await queryClient.invalidateQueries({ queryKey: ['notebooks'] })
    await queryClient.invalidateQueries({ queryKey: ['notes'] })
    await queryClient.invalidateQueries({ queryKey: ['tags'] })
    if (ws.selectedNotePath) {
      void queryClient.invalidateQueries({ queryKey: ['noteDetail', workspaceKey.value] })
    }
    invalidateGitStatus()
    message.success(
      t('wb.folderMoved', { name: moved.name, target: targetParent || t('folder.notebooks') })
    )
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('wb.folderMoveFailed'))
  }
}

// 附件燈箱/PDF/Code 預覽狀態
const previewAttachment = ref<AttachmentInfo | null>(null)
const showAttachmentModal = ref(false)

// Office 文件（docx / xlsx / pptx 等）改用 ONLYOFFICE 編輯器開啟
const officeAttachment = ref<AttachmentInfo | null>(null)
const showOfficeModal = ref(false)

// 桌面版：改用本機已安裝的程式開啟（系統預設／Word／WPS／LibreOffice／ONLYOFFICE 桌面版）
const externalOfficeAttachment = ref<AttachmentInfo | null>(null)
const showOfficeOpenModal = ref(false)

// 0. 分享模式：先取分享資訊（撤銷／無權限時整頁顯示錯誤）
const shareMetaQuery = useQuery({
  queryKey: computed(() => ['shareMeta', workspaceKey.value]),
  queryFn: () => shareSrc!.meta(),
  enabled: shareMode,
  retry: false
})

const shareRootLabel = computed(() => {
  const meta = shareMetaQuery.data.value
  if (!meta) return t('wb.shareMetaFallback')
  const name = meta.targetPath.split('/').filter(Boolean).pop() ?? meta.targetPath
  return meta.targetType === 'note' ? name.replace(/\.md$/i, '') : name
})

const listTitle = computed(() => (shareMode && ws.allSelected ? shareRootLabel.value : ws.listTitle))

// 1. 載入筆記本樹
const notebooksQuery = useQuery({
  queryKey: computed(() => ['notebooks', workspaceKey.value, session.privateUnlocked]),
  queryFn: () => (shareSrc ? shareSrc.notebooks() : webnoteApi.listNotebooks())
})

// 2. 載入標籤統計
const tagsQuery = useQuery({
  queryKey: computed(() => ['tags', workspaceKey.value, session.privateUnlocked]),
  queryFn: () => (shareSrc ? shareSrc.tags() : webnoteApi.listTags())
})

// 3. 載入中間欄筆記清單
const trashCountQuery = useQuery({
  queryKey: computed(() => ['trash', workspaceKey.value, '.trash']),
  queryFn: () => webnoteApi.listTrash('.trash'),
  enabled: !shareMode
})

const trashQuery = useQuery({
  queryKey: computed(() => ['trash', workspaceKey.value, ws.trashPath]),
  queryFn: () => webnoteApi.listTrash(ws.trashPath),
  enabled: computed(() => !shareMode && ws.trashPath.startsWith('.trash'))
})

/** 每一頁載入的筆記數；超過就靠「載入更多」累積，避免一次抓上千筆拖慢渲染 */
const NOTES_PAGE_SIZE = 200

const notesQuery = useInfiniteQuery({
  queryKey: computed(() => [
    'notes',
    workspaceKey.value,
    ws.selectedNotebook,
    ws.selectedTag,
    ws.selectedStarred,
    ws.selectedUnsynced,
    // 未同步清單內容隨 git status 變；納入 count 以免 discard 後仍顯示舊列
    ws.selectedUnsynced ? unsyncedCount.value : 0,
    ws.sortBy,
    ws.sortDir,
    session.privateUnlocked
  ]),
  initialPageParam: 0,
  queryFn: async ({ pageParam, signal }) => {
    // 「未同步」：依 git status 的 .md 路徑逐篇取摘要（通常數量很少）。
    if (ws.selectedUnsynced && !shareSrc) {
      const paths = [...unsyncedNotePaths.value]
      const offset = Number(pageParam) || 0
      if (offset > 0) {
        return { items: [], total: paths.length, offset, limit: NOTES_PAGE_SIZE }
      }
      const items: NoteSummary[] = []
      for (const path of paths) {
        try {
          const detail = await webnoteApi.getNote(path, signal)
          items.push({
            path: detail.path,
            title: detail.title,
            notebook: detail.notebook,
            tags: detail.tags,
            starred: detail.starred,
            created: detail.created,
            modified: detail.modified,
            excerpt: detail.excerpt ?? '',
            thumbnailAsset: detail.thumbnailAsset,
            thumbStatus: detail.thumbStatus,
            hasAttachments: Boolean(detail.attachments?.length),
            isPrivate: detail.isPrivate,
            etag: detail.etag
          })
        } catch {
          // 已刪除／無法讀取的路徑略過
        }
      }
      return { items, total: items.length, offset: 0, limit: NOTES_PAGE_SIZE }
    }
    const offset = Number(pageParam) || 0
    return shareSrc
      ? shareSrc.notes(
          {
            notebook: ws.selectedNotebook || undefined,
            tag: ws.selectedTag || undefined,
            starred: ws.selectedStarred || undefined,
            sortBy: ws.sortBy,
            sortDir: ws.sortDir,
            offset,
            limit: NOTES_PAGE_SIZE
          },
          signal
        )
      : webnoteApi.listNotes(
          {
            notebook: ws.selectedNotebook || undefined,
            tag: ws.selectedTag || undefined,
            starred: ws.selectedStarred || undefined,
            sortBy: ws.sortBy,
            sortDir: ws.sortDir,
            includePrivate: session.privateUnlocked,
            offset,
            limit: NOTES_PAGE_SIZE
          },
          signal
        )
  },
  getNextPageParam: (lastPage, allPages) => {
    if (ws.selectedUnsynced) return undefined
    const loaded = allPages.reduce((sum, p) => sum + (p.items?.length ?? 0), 0)
    if (!lastPage.items?.length) return undefined
    if (loaded >= (lastPage.total ?? 0)) return undefined
    return loaded
  },
  // 同庫內換資料夾／篩選先留上一份；跨筆記庫不可留（否則切庫會短暫顯示舊庫清單）
  placeholderData: (previousData, previousQuery) => {
    if (previousData == null || !previousQuery) return undefined
    if (previousQuery.queryKey[1] !== workspaceKey.value) return undefined
    return previousData
  }
})

/** 已載入的全部筆記（攤平分頁） */
const noteItems = computed(() => notesQuery.data.value?.pages.flatMap((p) => p.items ?? []) ?? [])
/** 後端回報的總筆數（第一頁即為全部總數） */
const noteTotal = computed(() => notesQuery.data.value?.pages[0]?.total ?? 0)
const noteHasMore = computed(() => Boolean(notesQuery.hasNextPage.value))
const noteLoadingMore = computed(() => notesQuery.isFetchingNextPage.value)
/** 清單「身分」：這些條件變了才需要捲回頂端；分頁載入不會改變它 */
const noteListResetKey = computed(() =>
  [
    workspaceKey.value,
    ws.selectedNotebook,
    ws.selectedTag,
    ws.selectedStarred,
    ws.selectedUnsynced,
    ws.sortBy,
    ws.sortDir
  ].join('|')
)

function loadMoreNotes() {
  if (notesQuery.hasNextPage.value && !notesQuery.isFetchingNextPage.value) {
    void notesQuery.fetchNextPage()
  }
}

// 4. 載入目前選取的單篇筆記詳情
const activeNoteQuery = useQuery({
  queryKey: computed(() => ['noteDetail', workspaceKey.value, ws.selectedNotePath, session.privateUnlocked]),
  queryFn: ({ signal }) =>
    shareSrc ? shareSrc.note(ws.selectedNotePath, signal) : webnoteApi.getNote(ws.selectedNotePath, signal),
  enabled: computed(() => Boolean(ws.selectedNotePath)),
  retry: false,
  // 同庫換篇保留上一篇；跨庫或已清空選取則不要留（切庫否則會整頁還是舊筆記）
  placeholderData: (previousData, previousQuery) => {
    if (previousData == null || !previousQuery) return undefined
    if (previousQuery.queryKey[1] !== workspaceKey.value) return undefined
    if (!ws.selectedNotePath) return undefined
    return previousData
  }
})

/** 詳情：沒選筆記時強制空白（避免 keepPreviousData 在 enabled=false 時仍吐舊篇） */
const detailNote = computed(() => {
  if (!ws.selectedNotePath) return null
  return activeNoteQuery.data.value ?? null
})

// 路徑被清掉時不要留在行動端「空白詳情」頁（只顯示「從左側選擇一篇筆記」）
watch(
  () => ws.selectedNotePath,
  (path) => {
    if (!path && ws.mobileShowDetail) ws.mobileShowDetail = false
  }
)

// 「篩選這個清單」觸發時，把目前選取的目錄／標籤／星號帶給後端 SearchScoped
const activeSearchScope = computed(() => {
  if (shareSrc || searchOrigin.value !== 'list') return undefined
  const notebook = ws.selectedNotebook || undefined
  const tag = ws.selectedTag || undefined
  const starred = ws.selectedStarred || undefined
  if (!notebook && !tag && !starred) return undefined
  return { notebook, tag, starred }
})

const activeSearchScopeLabel = computed(() => {
  if (shareMode) return shareRootLabel.value
  if (searchOrigin.value === 'list' && activeSearchScope.value) return listTitle.value
  return ''
})

// 5. 全文檢索查詢（分享閱讀時改打分享範圍搜尋 API；清單篩選時帶入目前分類範圍）
const searchHitsQuery = useQuery({
  queryKey: computed(() => [
    shareSrc ? 'shareSearch' : 'ftsSearch',
    workspaceKey.value,
    debouncedActiveSearchQuery.value,
    activeSearchScope.value?.notebook ?? '',
    activeSearchScope.value?.tag ?? '',
    activeSearchScope.value?.starred ? '1' : '',
    shareSrc ? props.share?.kind : session.privateUnlocked
  ]),
  queryFn: ({ signal }) =>
    shareSrc
      ? shareSrc.search(debouncedActiveSearchQuery.value, signal)
      : webnoteApi.search(debouncedActiveSearchQuery.value, session.privateUnlocked, activeSearchScope.value),
  enabled: computed(
    () => showSearchModal.value && debouncedActiveSearchQuery.value.trim().length > 0
  )
})

// 當列表載入完成且目前未選取有效筆記時，桌面版預設自動選取第一篇
watch(
  () => noteItems.value,
  (items) => {
    if (!items || items.length === 0) return
    if (!ws.selectedNotePath) {
      ws.selectedNotePath = items[0].path
    }
  },
  { immediate: true }
)

function requestUnlockWithCallback(cb?: () => void) {
  // 私密區停用時不需要解鎖，直接執行原動作
  if (!session.privateZoneEnabled) {
    cb?.()
    return
  }
  unlockError.value = ''
  pendingPrivateAction.value = cb ?? null
  session.showPrivateUnlockModal = true
}

async function handleUnlockSubmit(pin: string) {
  unlockLoading.value = true
  unlockError.value = ''
  try {
    await session.unlockPrivate(pin)
    await queryClient.invalidateQueries()
    message.success(t('wb.private.unlocked'))
    if (pendingPrivateAction.value) {
      pendingPrivateAction.value()
      pendingPrivateAction.value = null
    }
  } catch (err) {
    unlockError.value = err instanceof Error ? err.message : t('wb.private.unlockFailed')
  } finally {
    unlockLoading.value = false
  }
}

async function handlePrivateSetup(pin: string) {
  unlockLoading.value = true
  unlockError.value = ''
  try {
    await session.setupPrivatePin(pin)
    await queryClient.invalidateQueries()
    message.success(t('wb.private.pinCreated'))
    if (pendingPrivateAction.value) {
      pendingPrivateAction.value()
      pendingPrivateAction.value = null
    }
  } catch (err) {
    unlockError.value = err instanceof Error ? err.message : t('wb.private.pinFailed')
  } finally {
    unlockLoading.value = false
  }
}

function handleLockPrivateNow() {
  session.lockPrivateZone()
  if (ws.selectedNotebook.startsWith('_private')) {
    ws.selectAll()
  }
  if (ws.selectedNotePath.startsWith('_private/')) {
    ws.selectedNotePath = ''
    ws.mobileShowDetail = false
  }
  void queryClient.invalidateQueries()
  message.info(t('wb.private.locked'))
}

async function handleCreateNote() {
  let targetNb = ws.selectedNotebook
  if (!targetNb) {
    // 若在「所有筆記」下新增，預設放入第一個非私密筆記本或根目錄
    const firstPublic = (notebooksQuery.data.value?.items ?? []).find((n) => !n.isPrivate)
    targetNb = firstPublic?.path ?? ''
  }
  if (targetNb.startsWith('_private') && !session.privateUnlocked) {
    requestUnlockWithCallback(() => {
      void handleCreateNote()
    })
    return
  }

  try {
    const created = await webnoteApi.createNote({
      notebook: targetNb,
      title: t('wb.newNote'),
      tags: ws.selectedTag ? [ws.selectedTag] : [],
      starred: ws.selectedStarred || undefined,
      content: ''
    })
    await queryClient.invalidateQueries({ queryKey: ['notes'] })
    await queryClient.invalidateQueries({ queryKey: ['notebooks'] })
    invalidateGitStatus()
    ws.openNote(created.path)
    message.success(t('wb.noteCreated'))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('wb.noteCreateFailed'))
  }
}

function confirmDeleteNotebook(node: NotebookNode) {
  dialog.warning({
    title: t('wb.deleteFolderTitle'),
    content: t('wb.deleteFolderBody', { name: node.name }),
    positiveText: t('wb.moveToTrash'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      try {
        await webnoteApi.deleteNotebook(node.path)
        const prefix = node.path + '/'
        if (ws.selectedNotebook === node.path || ws.selectedNotebook.startsWith(prefix)) {
          ws.selectAll()
        }
        if (ws.selectedNotePath === node.path || ws.selectedNotePath.startsWith(prefix)) {
          ws.selectedNotePath = ''
        }
        await queryClient.invalidateQueries({ queryKey: ['notebooks'] })
        await queryClient.invalidateQueries({ queryKey: ['notes'] })
        await queryClient.invalidateQueries({ queryKey: ['tags'] })
        message.success(t('wb.folderDeleted', { name: node.name }))
        void queryClient.invalidateQueries({ queryKey: ['trash'] })
        invalidateGitStatus()
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('wb.folderDeleteFailed'))
      }
    }
  })
}

async function submitCreateNotebook() {
  const name = newNotebookName.value.trim().replace(/^\/+|\/+$/g, '')
  if (!name) return
  const path = newNotebookParent.value ? `${newNotebookParent.value}/${name}` : name
  try {
    const created = await webnoteApi.createNotebook(path)
    showCreateNbModal.value = false
    newNotebookName.value = ''
    await queryClient.invalidateQueries({ queryKey: ['notebooks'] })
    invalidateGitStatus()
    ws.selectNotebook(created.path)
    message.success(t('wb.folderCreated', { path: created.path }))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('wb.folderCreateFailed'))
  }
}

function handleNoteSaved(updated: NoteDetail) {
  queryClient.setQueryData(['noteDetail', workspaceKey.value, updated.path, session.privateUnlocked], updated)
  void queryClient.invalidateQueries({ queryKey: ['notes'] })
  void queryClient.invalidateQueries({ queryKey: ['notebooks'] })
  void queryClient.invalidateQueries({ queryKey: ['tags'] })
  invalidateGitStatus()
}

function handleNoteMoved(moved: NoteDetail) {
  ws.openNote(moved.path)
  void queryClient.invalidateQueries({ queryKey: ['notes'] })
  void queryClient.invalidateQueries({ queryKey: ['notebooks'] })
  invalidateGitStatus()
}

// 拖曳筆記到左側筆記本（或根目錄）：與 NoteDetailPane 的移動相同走 /notes/move，可一次多則
async function handleDropMoveNote({ notePaths, targetNotebook }: { notePaths: string[]; targetNotebook: string }) {
  const visible = noteItems.value
  const toMove = notePaths.filter((p) => {
    const current = visible.find((n) => n.path === p)
    return !(current && (current.notebook ?? '') === targetNotebook)
  })
  if (toMove.length === 0) return
  let moved = 0
  const failed: string[] = []
  for (const notePath of toMove) {
    try {
      const res = await webnoteApi.moveNote(notePath, { targetNotebook })
      if (ws.selectedNotePath === notePath) ws.selectedNotePath = res.path
      moved++
    } catch (err) {
      failed.push(err instanceof Error ? err.message : notePath)
    }
  }
  const label = targetNotebook || t('note.rootNotebook')
  if (failed.length) message.warning(t('wb.dragMovedPartial', { count: moved, label, failed: failed.length, first: failed[0] }))
  else message.success(t('wb.dragMoved', { count: moved, label }))
  clearSelection()
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: ['notes'] }),
    queryClient.invalidateQueries({ queryKey: ['notebooks'] }),
    queryClient.invalidateQueries({ queryKey: ['tags'] })
  ])
  invalidateGitStatus()
}

/** 複選「移動」：開筆記本選擇器（行動端主路徑；桌面也可當拖放備援） */
const showBulkMoveModal = ref(false)
const bulkMoveTarget = ref('')
const bulkMoving = ref(false)

const bulkMoveNotebookOptions = computed(() => {
  const opts: { label: string; value: string }[] = [{ label: t('list.bulkMoveRoot'), value: '' }]
  const walk = (nodes: NotebookNode[]) => {
    for (const n of nodes) {
      if (n.isPrivate && !session.privateUnlocked) continue
      opts.push({ label: n.path, value: n.path })
      if (n.children?.length) walk(n.children)
    }
  }
  walk(notebooksQuery.data.value?.items ?? [])
  return opts
})

function openBulkMove() {
  if (checkedPaths.value.length === 0) return
  bulkMoveTarget.value = ''
  showBulkMoveModal.value = true
}

async function confirmBulkMove() {
  if (bulkMoving.value || checkedPaths.value.length === 0) return
  bulkMoving.value = true
  try {
    await handleDropMoveNote({ notePaths: [...checkedPaths.value], targetNotebook: bulkMoveTarget.value })
    showBulkMoveModal.value = false
  } finally {
    bulkMoving.value = false
  }
}

// ---- 複選 ----
const checkedPaths = ref<string[]>([])
// Shift 範圍選取的錨點
const anchorPath = ref('')

function clearSelection() {
  checkedPaths.value = []
  anchorPath.value = ''
}

/**
 * 長按筆記列（行動端）：切換該列的複選狀態。
 *
 * 觸控裝置沒有 Ctrl／Shift，原本複選與「批次移至垃圾桶」在手機上根本按不出來；
 * 長按是最不用學習的手勢。**不要**把「目前開啟的那則」自動納入——
 * 手機上長按一列卻看到「已選 2 則」很莫名其妙；第一下長按就是選這一則，
 * 之後再長按（或點選）其他列才累加。
 */
function handleLongPressNote(note: NoteSummary) {
  const set = new Set(checkedPaths.value)
  if (set.has(note.path)) set.delete(note.path)
  else set.add(note.path)
  checkedPaths.value = [...set]
  anchorPath.value = note.path
}

function selectAllVisible() {
  const items = noteItems.value
  checkedPaths.value = items.map((n) => n.path)
  anchorPath.value = items[0]?.path ?? ''
}

/**
 * 單一筆記的「移至垃圾桶」（行動端左滑露出刪除、桌機也能走同一條路）。
 *
 * 與批次刪除共用同一套語意：只搬進 `.trash`、只有這篇在用的圖片一起移走，
 * 不會真的抹掉檔案——所以用 warning 而不是 error 樣式的確認框。
 */
async function toggleStarNote(note: NoteSummary) {
  if (shareMode) return
  try {
    const detail = await webnoteApi.getNote(note.path)
    await webnoteApi.updateNote(note.path, {
      title: detail.title,
      tags: detail.tags ?? [],
      starred: !detail.starred,
      content: detail.content,
      expectedEtag: detail.etag
    })
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['notes'] }),
      queryClient.invalidateQueries({ queryKey: ['notebooks'] }),
      queryClient.invalidateQueries({ queryKey: ['noteDetail', workspaceKey.value, note.path] })
    ])
    invalidateGitStatus()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('note.saveFailed'))
  }
}

function confirmDeleteNote(note: NoteSummary) {
  dialog.warning({
    title: t('wb.noteTrashTitle'),
    content: t('wb.noteTrashBody', { title: note.title }),
    positiveText: t('wb.noteTrashOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      try {
        await webnoteApi.deleteNote(note.path)
        message.success(t('wb.noteTrashed', { title: note.title }))
        if (ws.selectedNotePath === note.path) {
          ws.selectedNotePath = ''
          ws.mobileShowDetail = false
        }
        checkedPaths.value = checkedPaths.value.filter((p) => p !== note.path)
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ['notes'] }),
          queryClient.invalidateQueries({ queryKey: ['notebooks'] }),
          queryClient.invalidateQueries({ queryKey: ['tags'] }),
          queryClient.invalidateQueries({ queryKey: ['trash'] })
        ])
        invalidateGitStatus()
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('wb.trashFailed'))
      }
    }
  })
}

function confirmBulkDelete() {
  const paths = [...checkedPaths.value]
  if (paths.length === 0) return
  dialog.warning({
    title: t('wb.noteTrashTitle'),
    content: t('wb.ledgerTrashBody', { count: paths.length }),
    positiveText: t('wb.noteTrashOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      let deleted = 0
      const failed: string[] = []
      for (const p of paths) {
        try {
          await webnoteApi.deleteNote(p)
          deleted++
          if (ws.selectedNotePath === p) ws.selectedNotePath = ''
        } catch (err) {
          failed.push(err instanceof Error ? err.message : p)
        }
      }
      clearSelection()
      if (failed.length) message.warning(t('wb.notesTrashedPartial', { count: deleted, failed: failed.length, first: failed[0] }))
      else message.success(t('wb.notesTrashed', { count: deleted }))
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['notes'] }),
        queryClient.invalidateQueries({ queryKey: ['notebooks'] }),
        queryClient.invalidateQueries({ queryKey: ['tags'] }),
        queryClient.invalidateQueries({ queryKey: ['trash'] })
      ])
      invalidateGitStatus()
    }
  })
}

function toggleNoteChecked(notePath: string, seed: string[] = checkedPaths.value) {
  const set = new Set(seed)
  if (set.has(notePath)) set.delete(notePath)
  else set.add(notePath)
  checkedPaths.value = [...set]
  anchorPath.value = notePath
}

function handleSelectNote(note: NoteSummary, mods: { ctrl: boolean; shift: boolean } = { ctrl: false, shift: false }) {
  const items = noteItems.value
  if (mods.shift) {
    const from = items.findIndex((n) => n.path === anchorPath.value)
    const to = items.findIndex((n) => n.path === note.path)
    if (from >= 0 && to >= 0) {
      const [lo, hi] = from < to ? [from, to] : [to, from]
      checkedPaths.value = items.slice(lo, hi + 1).map((n) => n.path)
    } else {
      checkedPaths.value = [note.path]
      anchorPath.value = note.path
    }
    return
  }
  if (mods.ctrl) {
    // 尚未開始複選時，先把目前開啟的那則納入，讓「點一筆再 Ctrl 點另一筆」得到 2 筆
    const seed =
      checkedPaths.value.length === 0 && ws.selectedNotePath && items.some((n) => n.path === ws.selectedNotePath)
        ? [ws.selectedNotePath]
        : checkedPaths.value
    toggleNoteChecked(note.path, seed)
    return
  }
  // 已在複選（長按進入）：行動端沒有 Ctrl，一般點擊改為切換選取，不要清掉再開筆記
  if (checkedPaths.value.length > 0) {
    toggleNoteChecked(note.path)
    return
  }
  clearSelection()
  anchorPath.value = note.path
  clearSearchHighlight()
  // 切換前非阻塞自動儲存：不 await，避免卡死點擊
  detailPaneRef.value?.flushSaveIfDirty?.()
  if (note.isPrivate && !session.privateUnlocked) {
    requestUnlockWithCallback(() => ws.openNote(note.path))
    return
  }
  ws.openNote(note.path)
}

// 切換筆記本、標籤、星號、垃圾桶或篩選後，清掉不在畫面上的選取
watch(
  () => [ws.selectedNotebook, ws.selectedTag, ws.selectedStarred, ws.selectedUnsynced, ws.trashPath],
  () => clearSelection()
)

function openNoteDiff(path: string) {
  noteDiffPath.value = path
  showNoteDiff.value = true
}

function confirmDiscardNote(path: string) {
  dialog.warning({
    title: t('note.discardTitle'),
    content: t('note.discardBody'),
    positiveText: t('note.discardConfirm'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => {
      void (async () => {
        // 由後端回傳的 restoredPath／removedPath 決定選取行為，不依賴可能過期或尚未載入的
        // gitStatusQuery：搬移過的筆記會還原回原始（HEAD）路徑；單純新增的未追蹤筆記則被刪除。
        try {
          await detailPaneRef.value?.prepareForDiscard?.()
          const res = await webnoteApi.discardNoteChanges(path)
          detailPaneRef.value?.finishDiscard?.()
          message.success(t('note.discarded'))
          invalidateGitStatus()
          await queryClient.invalidateQueries({ queryKey: ['notes'] })
          await queryClient.invalidateQueries({ queryKey: ['notebooks'] })
          await queryClient.invalidateQueries({ queryKey: ['tags'] })
          if (res.restoredPath) {
            if (ws.selectedNotePath === path) {
              ws.openNote(res.restoredPath)
            }
            await queryClient.invalidateQueries({
              queryKey: ['noteDetail', workspaceKey.value, res.restoredPath]
            })
          } else if (res.removedPath && ws.selectedNotePath === path) {
            ws.selectedNotePath = ''
            ws.mobileShowDetail = false
          } else {
            await queryClient.invalidateQueries({
              queryKey: ['noteDetail', workspaceKey.value, path]
            })
          }
        } catch (err) {
          detailPaneRef.value?.cancelDiscard?.()
          message.error(err instanceof Error ? err.message : t('note.discardFailed'))
        }
      })()
    }
  })
}
watch(
  () => noteItems.value,
  (items) => {
    if (!items) return
    const visible = new Set(items.map((n) => n.path))
    checkedPaths.value = checkedPaths.value.filter((p) => visible.has(p))
  }
)

// 鍵盤：Esc 取消選取；在清單區按 Ctrl/⌘+A 全選（輸入框與編輯器內保留原本的全選）
useEventListener(window, 'keydown', (e: KeyboardEvent) => {
  if (e.key === 'Escape') {
    if (showBulkMoveModal.value) {
      showBulkMoveModal.value = false
      return
    }
    if (checkedPaths.value.length > 0 && !showCreateNbModal.value && !showRenameNbModal.value) {
      clearSelection()
      return
    }
  }
  if (!shareMode && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'a') {
    const target = e.target as HTMLElement | null
    if (target?.closest('input, textarea, [contenteditable="true"], .ProseMirror')) return
    if (!target?.closest('.note-list')) return
    e.preventDefault()
    selectAllVisible()
  }
})

function handleNoteDeleted(deletedPath: string) {
  if (ws.selectedNotePath === deletedPath) {
    ws.selectedNotePath = ''
    ws.mobileShowDetail = false
  }
  void queryClient.invalidateQueries({ queryKey: ['notes'] })
  void queryClient.invalidateQueries({ queryKey: ['notebooks'] })
  void queryClient.invalidateQueries({ queryKey: ['tags'] })
  invalidateGitStatus()
}

function confirmEmptyTrash() {
  dialog.warning({
    title: t('wb.emptyTrashTitle'),
    content: t('wb.emptyTrashBody'),
    positiveText: t('wb.emptyTrashOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      try {
        const res = await webnoteApi.emptyTrash()
        const extra = res.kept > 0 ? t('wb.emptyTrashKept', { count: res.kept }) : ''
        message.success(t('wb.emptyTrashDone', { count: res.deleted }) + extra)
        await queryClient.invalidateQueries({ queryKey: ['trash'] })
        invalidateGitStatus()
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('wb.emptyTrashFailed'))
      }
    }
  })
}

async function restoreTrashEntry(id: string) {
  try {
    const res = await webnoteApi.restoreTrash(id)
    message.success(t('wb.restored', { path: res.path }))
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['trash'] }),
      queryClient.invalidateQueries({ queryKey: ['notes'] }),
      queryClient.invalidateQueries({ queryKey: ['notebooks'] }),
      queryClient.invalidateQueries({ queryKey: ['tags'] })
    ])
    invalidateGitStatus()
    if (res.kind === 'notebook') {
      ws.selectNotebook(res.path)
      ws.selectedNotePath = ''
      return
    }
    const dir = res.path.split('/').slice(0, -1).join('/')
    if (dir) ws.selectNotebook(dir)
    else ws.selectAll()
    ws.openNote(res.path)
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('wb.restoreFailed'))
  }
}

function trashTitle(path: string) {
  if (!path || path === '.trash') return t('wb.trash')
  const name = path.split('/').pop() ?? t('wb.trash')
  const idx = name.indexOf('_')
  return t('wb.trashPath', { name: idx > 0 ? name.slice(idx + 1) : name })
}

function openTrashItem(item: TrashItem) {
  if (item.kind === 'folder') {
    ws.selectTrash(item.path)
    ws.selectedNotePath = ''
    return
  }
  if (item.kind === 'note') {
    ws.openNote(item.path)
    return
  }
  message.info(t('wb.assetRestoreHint'))
}

function goTrashUp() {
  const parent = ws.trashPath.split('/').slice(0, -1).join('/')
  ws.selectTrash(parent || '.trash')
  ws.selectedNotePath = ''
}

// 搜尋結果：切到該筆記所在的筆記本、開啟筆記，並在清單中高亮、捲動到那一則。
// 桌面版搜尋面板維持開啟方便連續點選；手機／窄螢幕（<640px）點選後自動收起。
const searchTriggerRef = ref<HTMLElement | null>(null)
const searchInputRef = ref<HTMLInputElement | null>(null)
const mobileSearchTriggerRef = ref<HTMLElement | null>(null)
const mobileSearchInputRef = ref<HTMLInputElement | null>(null)
const listSearchAnchorRef = ref<HTMLElement | null>(null)
const paletteRef = ref<InstanceType<typeof CommandPalette> | null>(null)

const activeSearchAnchor = computed(() => {
  if (searchOrigin.value === 'list') return listSearchAnchorRef.value
  if (searchOrigin.value === 'mobile-global') return mobileSearchTriggerRef.value
  return searchTriggerRef.value
})

function openGlobalSearch(mobile: boolean) {
  searchOrigin.value = mobile ? 'mobile-global' : 'desktop-global'
  showSearchModal.value = true
}

function openListSearch(anchor: HTMLElement | null) {
  listSearchAnchorRef.value = anchor
  searchOrigin.value = 'list'
  showSearchModal.value = true
}

// 標頭輸入框的鍵盤事件：↑↓ / Enter 交給結果面板處理，Esc 由面板統一關閉
function onSearchInputKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') return
  paletteRef.value?.handleKey(e)
}
// 左側筆記本欄的外層元素：搜尋面板的寬度與左緣對齊它
const sidebarRef = ref<HTMLElement | null>(null)
const searchHighlightPath = ref('')
const searchHighlightNotebook = ref('')
// 搜尋關鍵字：帶到右側編輯器內標黃並定位第一個符合處
const searchHighlightTerms = ref<string[]>([])

function clearSearchHighlight() {
  searchHighlightPath.value = ''
  searchHighlightTerms.value = []
}

async function applySearchHit(hit: SearchHit) {
  const nb = hit.notebook ?? ''
  if (searchOrigin.value !== 'list') {
    ws.filterText = ''
    if (nb) ws.selectNotebook(nb)
    else ws.selectAll()
  }
  ws.openNote(hit.path)
  // 先清空再設定，點同一筆結果時也能重新觸發捲動與高亮動畫
  clearSearchHighlight()
  await nextTick()
  searchHighlightNotebook.value = nb
  searchHighlightPath.value = hit.path
  searchHighlightTerms.value = activeSearchQuery.value.trim().split(/\s+/).filter(Boolean)
}

function handleSelectSearchHit(hit: SearchHit) {
  // 手機／窄螢幕點選搜尋結果後自動收起面板，避免擋住編輯區
  if (window.innerWidth < 640) {
    showSearchModal.value = false
  }
  if (hit.isPrivate && !session.privateUnlocked) {
    requestUnlockWithCallback(() => void applySearchHit(hit))
    return
  }
  void applySearchHit(hit)
}

// 使用者改去別的筆記本、標籤、星號或垃圾桶後，取消搜尋高亮
watch(
  () => [ws.selectedNotebook, ws.selectedTag, ws.selectedStarred, ws.trashPath],
  () => {
    if (!searchHighlightPath.value) return
    if (
      ws.selectedNotebook !== searchHighlightNotebook.value ||
      ws.selectedTag ||
      ws.selectedStarred ||
      ws.trashPath
    ) {
      clearSearchHighlight()
    }
  },
  { flush: 'post' }
)

// 桌面版改用外部程式開啟 Office 附件後，使用者在該程式存檔會直接改寫磁碟上的檔案。
// 回到 App 視窗時重新抓取筆記詳情，附件清單（大小／時間）才會是新的。
watch(showOfficeOpenModal, async (open, wasOpen) => {
  if (!open && wasOpen && session.isDesktop) {
    await queryClient.invalidateQueries({ queryKey: ['noteDetail', workspaceKey.value] })
  }
})

function openAttachmentPreview(att: AttachmentInfo) {
  // 行動端：Office 檔與 PDF 在 WebView 裡都看不動（沒有內建 PDF 檢視器、也沒有 Office 引擎），
  // 一律交給系統已安裝的 App；純 WSA 沒有 Android App 時，原生層會退而轉交給 Windows。
  // 只有「原生殼層＋行動端」才這樣走，手機瀏覽器（沒有原生橋接）仍維持原本的內嵌預覽。
  if (
    (att.kind === 'office' || att.kind === 'pdf') &&
    session.isMobile &&
    isNative() &&
    !shareMode
  ) {
    openAttachmentOnMobile(att)
    return
  }
  if (att.kind === 'office') {
    // 桌面版：附件就在本機磁碟上，交給系統已安裝的程式開啟最快、也最完整
    //（編輯後直接存回同一個檔案，fsnotify 會自動重建索引）。
    // 分享／唯讀情境仍走 ONLYOFFICE，避免把實體檔交給外部程式而繞過權限。
    if (session.isDesktop && !session.isMobile && !shareMode && ws.selectedNotePath) {
      externalOfficeAttachment.value = att
      showOfficeOpenModal.value = true
      return
    }
    officeAttachment.value = att
    showOfficeModal.value = true
    return
  }
  previewAttachment.value = att
  showAttachmentModal.value = true
}

/**
 * 行動端把附件交給系統 App 開啟；真的沒有可用 App 才退回「下載」。
 *
 * 這條路徑由原生層先查「有沒有真的能開這個 MIME 的 Android App」：
 * 有就跳系統 chooser；只有 WSA 的 Windows 轉交器時，把檔案交給 Windows
 * （檔案會落在電腦的下載資料夾，由 Windows 的檔案關聯開啟）。
 */
function openAttachmentOnMobile(att: AttachmentInfo): void {
  const notePath = ws.selectedNotePath
  if (!notePath) return
  void openAttachmentInSystemApp(
    webnoteApi.buildAssetUrl(notePath, att.relPath),
    att.name
  ).then((result) => {
    if (result.ok) {
      if (result.via === 'windows') {
        message.info(t('wb.assetOpenedWindows', { name: att.name }))
      }
      return
    }
    message.warning(t('wb.assetFallbackDownload', { reason: result.reason }))
    downloadAttachment(
      webnoteApi.buildAssetUrl(notePath, att.relPath, { download: true }),
      att.name
    )
  })
}

const previewUrls = computed(() => {
  if (!previewAttachment.value || !ws.selectedNotePath) {
    return { assetUrl: '', downloadUrl: '', rawTextUrl: '' }
  }
  const rel = previewAttachment.value.relPath
  if (shareSrc) {
    return {
      assetUrl: shareSrc.assetUrl(ws.selectedNotePath, rel),
      downloadUrl: shareSrc.assetUrl(ws.selectedNotePath, rel, { download: true }),
      rawTextUrl: shareSrc.assetUrl(ws.selectedNotePath, rel, { rawText: true })
    }
  }
  return {
    assetUrl: webnoteApi.buildAssetUrl(ws.selectedNotePath, rel),
    downloadUrl: webnoteApi.buildAssetUrl(ws.selectedNotePath, rel, { download: true }),
    rawTextUrl: webnoteApi.buildAssetUrl(ws.selectedNotePath, rel, { rawText: true })
  }
})

/** 燈箱「複製圖片」：圖片本體進剪貼簿，文字格式只放相對路徑（不外洩 token） */
async function copyPreviewImage(): Promise<boolean> {
  const att = previewAttachment.value
  const url = previewUrls.value.assetUrl
  if (!att || !url) return false
  try {
    await copyImageToClipboard(url, buildCopiedImageRepresentations(att.relPath, att.name))
    message.success(t('editor.imageCopied'))
    return true
  } catch (err) {
    console.error('copyPreviewImage failed', err)
    const detail = err instanceof Error ? `${err.name}: ${err.message}` : String(err)
    message.error(`${t('editor.copyImageFailed')}（${detail}）`)
    return false
  }
}

const rebuildingIndex = ref(false)
async function triggerRebuildIndex() {
  rebuildingIndex.value = true
  try {
    const res = await webnoteApi.rebuildIndex()
    await queryClient.invalidateQueries()
    message.success(t('wb.indexRebuilt', { count: res.indexed }))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('wb.indexRebuildFailed'))
  } finally {
    rebuildingIndex.value = false
  }
}

// 統一的「登出」流程：確認 → 斷開 Git 授權並清 cookie → 清快取 → 導向 /login
const { confirmLogout: handleLogout } = useLogout(() => gitStatusQuery.data.value)

/** 直連模式（未啟用 git-note service）停用所有分享入口，僅以提示說明原因。 */
const shareDisabledReason = t('wb.shareDisabledReason')

function openShare(targetType: ShareTargetType, targetPath: string) {
  if (!session.canShare) {
    message.warning(shareDisabledReason)
    return
  }
  if (!targetPath || targetPath.startsWith('_private') || targetPath.startsWith('.trash')) {
    message.warning(t('wb.sharePathInvalid'))
    return
  }
  shareTargetType.value = targetType
  shareTargetPath.value = targetPath
  showShareModal.value = true
}

const shareErrorText = computed(() => {
  const err = shareMetaQuery.error.value
  if (!err) return ''
  return err instanceof Error ? err.message : t('wb.shareOpenFailed')
})

function handleUserMenuSelect(key: string | number) {
  switch (String(key)) {
    case 'switch-repo':
      void router.push('/workspace/select')
      break
    case 'admin-settings':
      void router.push('/admin/settings')
      break
    case 'settings':
      void router.push('/settings')
      break
    case 'rebuild-index':
      void triggerRebuildIndex()
      break
    case 'logout':
      handleLogout()
      break
    case 'download-ios':
    case 'download-android':
    case 'download-desktop': {
      const id = String(key).slice('download-'.length) as AppDownloadId
      // 原生 App 內 window.open 已被改走系統瀏覽器／商店 App（見 native-actions）
      window.open(APP_DOWNLOAD_URLS[id], '_blank', 'noopener')
      break
    }
  }
}

async function handleGitSynced() {
  await queryClient.invalidateQueries()
}

// Ctrl+K / Cmd+K 全域快速檢索快捷鍵（分享閱讀時同樣可用，範圍限於該分享）
function openSearch() {
  searchInputRef.value?.focus()
  searchInputRef.value?.select()
  showSearchModal.value = true
}

useEventListener(window, 'keydown', (e: KeyboardEvent) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault()
    openSearch()
  }
})

// 連線後端 SSE：當 Obsidian 修改或同步檔案時即時刷新列表與筆記（debounce，避免狂刷卡住 UI）
let disconnectSSE: (() => void) | null = null
let sseRefreshTimer: ReturnType<typeof setTimeout> | null = null
let pendingDetailPath = ''

// workspaceKey 變化時：只取消「舊庫」的 in-flight 請求，並清 SSE debounce。
// 不可用 queryKey: ['notebooks'] 這種前綴取消——會把剛為新庫發出的請求一併杀掉，
// 側欄目錄就永遠空著（軟切庫實測踩過）。
watch(workspaceKey, (next, prev) => {
  if (!prev || next === prev) return
  if (sseRefreshTimer) {
    clearTimeout(sseRefreshTimer)
    sseRefreshTimer = null
  }
  pendingDetailPath = ''
  void queryClient.cancelQueries({
    predicate: (q) => Array.isArray(q.queryKey) && q.queryKey.includes(prev)
  })
})

/**
 * 行動端系統返回：由「頁面上最上層的東西」往下拆一層。
 *
 * 順序＝畫面上誰蓋在誰上面（Naive 浮層已由 `runAndroidBackHandlers` 統一先處理）：
 *   編輯器面板／燈箱縮放 > 自訂覆蓋層 > 目錄抽屜 > 詳情 > 複選 > 離開 App
 */
let stopAndroidBack: (() => void) | undefined
if (isMobileApp()) {
  stopAndroidBack = pushAndroidBackHandler(() => {
    if (
      document.querySelector('[data-android-back-layer="editor-upload"]') ||
      document.querySelector('[data-android-back-layer="editor-more"]')
    ) {
      pressEscape()
      return true
    }
    if (showBulkMoveModal.value) {
      showBulkMoveModal.value = false
      return true
    }
    if (showShareModal.value) {
      showShareModal.value = false
      return true
    }
    if (showSearchModal.value) {
      showSearchModal.value = false
      return true
    }
    if (showAttachmentModal.value) {
      // 圖片放大中：先縮回（燈箱聽 Escape），不要直接關預覽。
      if (document.querySelector('[data-android-back-layer="image-zoom"]')) {
        pressEscape()
        return true
      }
      showAttachmentModal.value = false
      return true
    }
    if (showOfficeModal.value) {
      showOfficeModal.value = false
      return true
    }
    if (showOfficeOpenModal.value) {
      showOfficeOpenModal.value = false
      return true
    }
    if (showSyncPreview.value) {
      showSyncPreview.value = false
      return true
    }
    if (showGitSyncPanel.value) {
      showGitSyncPanel.value = false
      return true
    }
    if (showCreateNbModal.value) {
      showCreateNbModal.value = false
      return true
    }
    if (showRenameNbModal.value) {
      showRenameNbModal.value = false
      return true
    }
    if (session.showPrivateUnlockModal) {
      session.showPrivateUnlockModal = false
      return true
    }
    /*
     * 目錄抽屜是 NDrawer（teleport 到 body、z-index 2000），一定蓋在
     * 「詳情／複選列」之上，所以必須先收它。
     */
    if (ws.mobileDrawerOpen) {
      ws.mobileDrawerOpen = false
      return true
    }
    // 詳情是行動端的上一層（列表 → 筆記），比垃圾桶層級與複選更靠前。
    if (ws.mobileShowDetail) {
      ws.mobileShowDetail = false
      return true
    }
    if (checkedPaths.value.length > 0) {
      clearSelection()
      return true
    }
    /*
     * 垃圾桶：往下鑽過就退一層；在垃圾桶最上層則離開垃圾桶、回到進來前的清單
     * （不是直接跳「再按一次離開」——使用者只是來看垃圾桶）。
     */
    if (!shareMode && ws.trashPath) {
      if (ws.trashPath === '.trash') ws.leaveTrash()
      else goTrashUp()
      return true
    }
    /*
     * 分享閱讀是從自己的筆記庫點進來的；分享頁沒有列在 URL 歷史的前一頁，
     * 所以「返回」直接回自己的庫（真的沒有庫才離開 App）。
     */
    if (shareMode && (session.workspace || session.hasWorkspace)) {
      void router.replace('/')
      return true
    }
    return consumeDoubleBackToExit(t('common.pressAgainToExit'))
  })
}

onMounted(() => {
  // 分享閱讀不連擁有者／瀏覽者自己的事件流與系統狀態
  if (shareMode) return
  disconnectSSE = webnoteApi.connectEvents((ev) => {
    if (ev.type !== 'note_updated' && ev.type !== 'note_deleted' && ev.type !== 'index_rebuilt') {
      return
    }
    if (ev.path && ev.path === ws.selectedNotePath) {
      pendingDetailPath = ev.path
    }
    if (sseRefreshTimer) clearTimeout(sseRefreshTimer)
    sseRefreshTimer = setTimeout(() => {
      sseRefreshTimer = null
      void queryClient.invalidateQueries({ queryKey: ['notes'] })
      void queryClient.invalidateQueries({ queryKey: ['notebooks'] })
      void queryClient.invalidateQueries({ queryKey: ['tags'] })
      // 僅在目前選中筆記被外部改動時刷新 detail，避免切換時整頁重載卡住
      if (pendingDetailPath && pendingDetailPath === ws.selectedNotePath) {
        void queryClient.invalidateQueries({
          queryKey: ['noteDetail', workspaceKey.value, pendingDetailPath]
        })
      }
      pendingDetailPath = ''
    }, 350)
  })

  // 索引／WAL 異常時友好提示（不阻塞 List）
  void webnoteApi.getSystemStatus().then((st) => {
    if (st.indexWarning) {
      message.warning(st.indexWarning, { duration: 8000 })
    }
  }).catch(() => {})
})

onBeforeUnmount(() => {
  stopAndroidBack?.()
  if (sseRefreshTimer) clearTimeout(sseRefreshTimer)
  disconnectSSE?.()
})
</script>

<template>
  <div v-if="shareMode && shareErrorText" class="share-error ws-header">
    <div class="share-error__card">
      <BrandMark class="w-9 h-9" />
      <h2>{{ t('wb.shareErrorTitle') }}</h2>
      <p>{{ shareErrorText }}</p>
      <p class="share-error__hint">{{ t('wb.shareErrorHint') }}</p>
      <button type="button" @click="router.push(props.share?.kind === 'shared' ? '/' : '/login')">
        {{ props.share?.kind === 'shared' ? t('wb.shareErrorBackToVault') : t('wb.shareErrorLogin') }}
      </button>
    </div>
  </div>

  <ThreePaneLayout
    v-else
    :sidebar-collapsed="ws.sidebarCollapsed"
    :mobile-drawer-open="ws.mobileDrawerOpen"
    :mobile-show-detail="ws.mobileShowDetail"
    @update:mobile-drawer-open="ws.mobileDrawerOpen = $event"
  >
    <!-- 頂部全域導覽列 -->
    <template #topbar>
      <header class="topbar h-12 px-3 border-b border-stone-200/80 dark:border-zinc-800 ws-header flex items-center justify-between gap-3 shrink-0">
        <div class="flex items-center gap-2 min-w-0">
          <!-- Mobile 漢堡選單 -->
          <button
            type="button"
            class="md:hidden p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-600 dark:text-zinc-300"
            @click="ws.mobileDrawerOpen = true"
          >
            <Menu class="w-5 h-5" />
          </button>

          <!-- Desktop 側欄收合切換 -->
          <button
            type="button"
            :title="t('wb.toggleSidebar')"
            class="hidden md:inline-flex p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-600 dark:text-zinc-300 cursor-pointer"
            @click="ws.sidebarCollapsed = !ws.sidebarCollapsed"
          >
            <PanelLeftOpen v-if="ws.sidebarCollapsed" class="w-4 h-4" />
            <PanelLeftClose v-else class="w-4 h-4" />
          </button>

          <!-- 窄機（<360dp）先收品牌標記：它是裝飾，切庫器與右側動作才是要按的。
               留著的話，頂列的圖示鈕只能維持 28px（滑鼠尺寸）。 -->
          <div class="flex items-center gap-2 shrink-0 max-[359px]:hidden">
            <BrandMark class="w-7 h-7" />
            <span class="font-bold text-sm text-slate-800 dark:text-zinc-100 tracking-tight whitespace-nowrap hidden sm:inline">
              GitNoteA
            </span>
          </div>

          <!-- 分享閱讀：空間切換器顯示目前分享範圍（唯讀），可切回我的筆記庫或切換其他分享 -->
          <!-- 當前庫 / 切庫（Git 登入顯示下拉） -->
          <WorkspaceSwitcher
            v-if="shareMode"
            mode="share"
            :share-label="shareRootLabel"
            :share-path="shareMetaQuery.data.value?.targetPath ?? ''"
            :share-kind="props.share?.kind"
            :share-id="props.share?.key"
          />
          <WorkspaceSwitcher v-else />
        </div>

        <!-- 中央：Ctrl+K 全文檢索（桌面）。手機列表已有篩選框，頂欄不再放放大鏡佔位。 -->
        <div
          ref="searchTriggerRef"
          class="hidden sm:flex shrink-0 flex-1 min-w-[80px] max-w-72 me-auto ms-2 px-3 py-1.5 rounded-lg bg-slate-100 dark:bg-zinc-800/90 border border-slate-200/80 dark:border-zinc-700/70 items-center gap-2 text-xs transition-colors focus-within:bg-white dark:focus-within:bg-zinc-900 focus-within:border-emerald-500/70 focus-within:ring-2 focus-within:ring-emerald-500/25"
        >
          <Search class="w-3.5 h-3.5 text-emerald-500 shrink-0" />
          <input
            ref="searchInputRef"
            v-model="searchQuery"
            type="text"
            :placeholder="shareMode ? t('wb.search.placeholderShare') : t('wb.search.placeholderAll')"
            class="flex-1 min-w-0 bg-transparent outline-none text-xs text-slate-700 dark:text-zinc-100 placeholder:text-slate-400"
            @focus="openGlobalSearch(false)"
            @input="openGlobalSearch(false)"
            @keydown="onSearchInputKeydown"
          />
          <kbd class="shrink-0 px-1.5 py-0.5 text-[10px] rounded bg-white dark:bg-zinc-900 border border-slate-200 dark:border-zinc-700 text-slate-400">
            Ctrl K
          </kbd>
        </div>

        <!-- 右側：一鍵同步、私密區、主題、使用者選單 -->
        <div class="flex items-center gap-1.5 shrink-0">
          <!-- 一鍵同步（僅 OAuth Git 模式） -->
          <div v-if="isOAuthGitMode || isLocalNotebook" class="flex items-center gap-1 shrink-0">
            <button
              type="button"
              :title="t('wb.sync.title')"
              :aria-label="t('wb.sync.label')"
              data-testid="sync-button"
              class="relative inline-flex items-center gap-1.5 px-2 sm:px-2.5 py-1 rounded-lg text-xs font-medium bg-emerald-600 hover:bg-emerald-500 text-white transition-colors cursor-pointer whitespace-nowrap shrink-0 disabled:opacity-50"
              :disabled="isOAuthGitMode && (session.reauthRequired || gitStatusQuery.isFetching.value)"
              @click="onSyncClick"
            >
              <RefreshCw
                class="w-3.5 h-3.5 shrink-0"
                :class="{ 'animate-spin': gitStatusQuery.isFetching.value }"
              />
              <span class="hidden sm:inline">{{ t('wb.sync.label') }}</span>
              <!-- 手機：文字收起後用一個小圓點表示「有未提交／落後」，不必再佔「已同步」文字 -->
              <span
                v-if="gitStatusQuery.data.value && gitSyncSummary && gitSyncSummary !== t('wb.sync.synced')"
                class="sm:hidden absolute -top-0.5 -end-0.5 w-2 h-2 rounded-full bg-amber-300 ring-2 ring-emerald-600"
                aria-hidden="true"
              />
            </button>
            <span
              v-if="session.reauthRequired"
              class="hidden sm:inline px-1.5 py-0.5 rounded bg-rose-500/20 text-rose-600 dark:text-rose-400 text-[10px] font-semibold whitespace-nowrap"
            >
              {{ t('wb.sync.authRequired') }}
            </span>
            <span
              v-else-if="gitSyncSummary"
              class="hidden md:inline text-[11px] text-slate-500 dark:text-zinc-400 max-w-[140px] truncate"
              :title="gitSyncSummary"
            >
              {{ gitSyncSummary }}
            </span>
          </div>

          <template v-if="session.privateZoneEnabled && !shareMode">
            <button
              v-if="session.gitMode && !session.privatePinConfigured"
              type="button"
              :title="t('wb.private.setupTitle')"
              class="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg text-xs bg-amber-500/12 text-amber-600 dark:text-amber-400 hover:bg-amber-500/20 transition-colors cursor-pointer whitespace-nowrap shrink-0"
              @click="requestUnlockWithCallback()"
            >
              <KeyRound class="w-3.5 h-3.5 shrink-0" />
              <span class="hidden md:inline">{{ t('wb.private.setupLabel') }}</span>
            </button>
            <button
              v-else-if="session.privateUnlocked"
              type="button"
              :title="t('wb.private.lockTitle')"
              class="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg text-xs bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/25 transition-colors cursor-pointer whitespace-nowrap shrink-0"
              @click="handleLockPrivateNow"
            >
              <ShieldCheck class="w-3.5 h-3.5 shrink-0" />
              <span class="hidden md:inline">{{ t('wb.private.unlockedLabel') }}</span>
            </button>
            <button
              v-else
              type="button"
              :title="t('wb.private.unlockTitle')"
              class="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg text-xs bg-amber-500/12 text-amber-600 dark:text-amber-400 hover:bg-amber-500/20 transition-colors cursor-pointer whitespace-nowrap shrink-0"
              @click="requestUnlockWithCallback()"
            >
              <Lock class="w-3.5 h-3.5 shrink-0" />
              <span class="hidden md:inline">{{ t('wb.private.unlockLabel') }}</span>
            </button>
          </template>

          <NDropdown
            trigger="click"
            placement="bottom-end"
            :options="themeOptions"
            @update:show="onThemeMenuShow"
            @select="(key: string | number) => session.setTheme(String(key) as ThemeId)"
          >
            <button
              type="button"
              :title="t('wb.theme.title')"
              class="p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-600 dark:text-zinc-300 cursor-pointer"
            >
              <Palette class="w-4 h-4" />
            </button>
          </NDropdown>

          <template v-if="shareMode">
            <button
              type="button"
              :title="t('wb.myVault')"
              class="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg text-xs hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-600 dark:text-zinc-300 cursor-pointer whitespace-nowrap shrink-0"
              @click="router.push('/')"
            >
              <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5 shrink-0" />
              <span class="hidden sm:inline">{{ t('wb.myVault') }}</span>
            </button>
          </template>

          <NDropdown
            v-if="!shareMode && session.gitMode"
            trigger="click"
            placement="bottom-end"
            :options="userMenuOptions"
            @select="handleUserMenuSelect"
          >
            <button
              type="button"
              class="inline-flex items-center gap-1.5 ps-1.5 pe-2 py-1 rounded-lg hover:bg-slate-100 dark:hover:bg-zinc-800 text-xs text-slate-700 dark:text-zinc-200 cursor-pointer whitespace-nowrap shrink-0"
              :title="accountLabel"
              data-testid="account-menu"
            >
              <img
                v-if="showAccountAvatar"
                :src="session.avatar"
                alt="avatar"
                class="w-5 h-5 rounded-full"
              />
              <span
                v-else
                class="w-5 h-5 rounded-full bg-slate-200 dark:bg-zinc-700 inline-flex items-center justify-center shrink-0"
                aria-hidden="true"
              >
                <User class="w-3.5 h-3.5" />
              </span>
              <span
                class="max-w-[90px] truncate"
                :class="accountLabel === 'local' || !showAccountAvatar ? 'inline' : 'hidden sm:inline'"
              >{{ accountLabel }}</span>
            </button>
          </NDropdown>

          <template v-else-if="!shareMode">
            <NDropdown
              trigger="click"
              placement="bottom-end"
              :options="localMoreOptions"
              @select="handleUserMenuSelect"
            >
              <button
                type="button"
                :title="t('wb.more')"
                class="p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-600 dark:text-zinc-300 cursor-pointer"
              >
                <MoreHorizontal class="w-4 h-4" />
              </button>
            </NDropdown>
            <button
              v-if="session.authEnabled"
              type="button"
              :title="t('wb.menu.logout')"
              class="p-1.5 rounded-lg hover:bg-rose-500/10 text-slate-500 hover:text-rose-500 cursor-pointer"
              @click="handleLogout()"
            >
              <LogOut class="w-4 h-4" />
            </button>
          </template>
        </div>
      </header>
      <!-- 手機／窄螢幕（<640px）：全文搜尋移到頂欄下方獨立一行，避免與頂部按鈕互擠或被遮住 -->
      <div class="sm:hidden px-3 py-1.5 border-b border-stone-200/80 dark:border-zinc-800 ws-header shrink-0">
        <div
          ref="mobileSearchTriggerRef"
          class="flex w-full px-3 py-1.5 rounded-lg bg-slate-100 dark:bg-zinc-800/90 border border-slate-200/80 dark:border-zinc-700/70 items-center gap-2 text-xs transition-colors focus-within:bg-white dark:focus-within:bg-zinc-900 focus-within:border-emerald-500/70 focus-within:ring-2 focus-within:ring-emerald-500/25"
        >
          <Search class="w-3.5 h-3.5 text-emerald-500 shrink-0" />
          <input
            ref="mobileSearchInputRef"
            v-model="searchQuery"
            type="text"
            :placeholder="shareMode ? t('wb.search.placeholderShare') : t('wb.search.placeholderAll')"
            class="flex-1 min-w-0 bg-transparent outline-none text-xs text-slate-700 dark:text-zinc-100 placeholder:text-slate-400"
            @focus="openGlobalSearch(true)"
            @input="openGlobalSearch(true)"
            @keydown="onSearchInputKeydown"
          />
        </div>
      </div>
    </template>

    <!-- 左欄：筆記本樹狀目錄與標籤雲 -->
    <template #sidebar>
      <div ref="sidebarRef" class="h-full min-h-0 flex flex-col overflow-hidden">
      <FolderTree
        class="flex-1 min-h-0"
        :notebooks="notebooksQuery.data.value?.items ?? []"
        :tags="tagsQuery.data.value?.items ?? []"
        :total-notes="notebooksQuery.data.value?.totalNotes ?? 0"
        :starred-count="notebooksQuery.data.value?.starredCount ?? 0"
        :unsynced-count="isOAuthGitMode ? unsyncedCount : -1"
        :selected-notebook="ws.selectedNotebook"
        :selected-tag="ws.selectedTag"
        :selected-starred="ws.selectedStarred"
        :selected-unsynced="ws.selectedUnsynced"
        :all-selected="ws.allSelected"
        :trash-selected="ws.trashPath.startsWith('.trash')"
        :trash-count="trashCountQuery.data.value?.items.length ?? 0"
        :private-unlocked="session.privateUnlocked"
        :readonly="shareMode"
        :notebook-draggable="notebookDraggable"
        :all-label="shareMode ? shareRootLabel : t('wb.allNotes')"
        @select-all="ws.selectAll()"
        @select-starred="ws.selectStarred()"
        @select-unsynced="ws.selectUnsynced()"
        @select-trash="ws.selectTrash()"
        @select-notebook="ws.selectNotebook($event)"
        @select-tag="ws.selectTag($event)"
        @request-unlock="(node: NotebookNode) => requestUnlockWithCallback(() => ws.selectNotebook(node.path))"
        @create-notebook="openCreateNotebook()"
        @create-child-notebook="(node: NotebookNode) => openCreateNotebook(node.path)"
        @rename-notebook="openRenameNotebook"
        @move-note="handleDropMoveNote"
        @move-notebook="handleMoveNotebook"
        @delete-notebook="confirmDeleteNotebook"
      />
      </div>
    </template>

    <!-- 中欄：筆記摘要卡片清單 -->
    <template #list>
      <TrashList
        v-if="!shareMode && ws.trashPath.startsWith('.trash')"
        :title="trashTitle(ws.trashPath)"
        :items="trashQuery.data.value?.items ?? []"
        :loading="trashQuery.isLoading.value"
        :can-go-up="ws.trashPath !== '.trash'"
        :selected-path="ws.selectedNotePath"
        @open="openTrashItem"
        @empty="confirmEmptyTrash"
        @restore="(item: TrashItem) => item.id && restoreTrashEntry(item.id)"
        @up="goTrashUp"
      />
      <NoteCardList
        v-else
        :title="listTitle"
        :readonly="shareMode"
        :notes="noteItems"
        :total="noteTotal"
        :loading="notesQuery.isLoading.value && !notesQuery.data.value"
        :selected-path="ws.selectedNotePath"
        :filter-text="ws.filterText"
        :sort-by="ws.sortBy"
        :sort-dir="ws.sortDir"
        :checked-paths="checkedPaths"
        :highlight-path="searchHighlightPath"
        :can-share="canShareNotebook"
        :share-disabled="!session.canShare"
        :share-disabled-reason="shareDisabledReason"
        :has-more="noteHasMore"
        :loading-more="noteLoadingMore"
        :reset-key="noteListResetKey"
        :thumbnail-url-builder="shareSrc ? shareSrc.thumbnailUrl : (p) => webnoteApi.buildNoteThumbnailUrl(p)"
        :asset-url-builder="shareSrc ? shareSrc.assetUrl : (note, file) => webnoteApi.buildAssetUrl(note, file)"
        @select="handleSelectNote"
        @bulk-delete="confirmBulkDelete"
        @bulk-move="openBulkMove"
        @clear-selection="clearSelection"
        @long-press="handleLongPressNote"
        @delete-note="confirmDeleteNote"
        @toggle-star="toggleStarNote"
        @create-note="handleCreateNote"
        @share="openShare('notebook', ws.selectedNotebook)"
        @load-more="loadMoreNotes"
        @update:filter-text="ws.filterText = $event"
        @filter-focus="openListSearch"
        @filter-keydown="onSearchInputKeydown"
        @change-sort="
          ({ sortBy, sortDir }) => {
            ws.sortBy = sortBy
            ws.sortDir = sortDir
          }
        "
      />
    </template>

    <!-- 右欄：筆記內容檢視與所見即所得編輯器 -->
    <template #detail>
      <NoteDetailPane
        ref="detailPaneRef"
        :key="workspaceKey"
        :search-terms="searchHighlightPath && searchHighlightPath === ws.selectedNotePath ? searchHighlightTerms : []"
        :note="detailNote"
        :loading="Boolean(ws.selectedNotePath) && activeNoteQuery.isLoading.value && !detailNote"
        :notebooks="notebooksQuery.data.value?.items ?? []"
        :readonly="shareMode"
        :scroll-scope="workspaceKey"
        :asset-url-builder="shareSrc ? shareSrc.assetUrl : undefined"
        :share-disabled="!session.canShare"
        :share-disabled-reason="shareDisabledReason"
        :git-unsynced="selectedNoteUnsynced"
        @saved="handleNoteSaved"
        @moved="handleNoteMoved"
        @deleted="handleNoteDeleted"
        @restore="restoreTrashEntry"
        @open-attachment="openAttachmentPreview"
        @back-to-list="ws.mobileShowDetail = false"
        @share="(path: string) => openShare('note', path)"
        @diff="openNoteDiff"
        @discard="confirmDiscardNote"
      />
    </template>
  </ThreePaneLayout>

  <NoteDiffModal v-model:show="showNoteDiff" :path="noteDiffPath" />

  <ShareModal
    v-if="!shareMode"
    v-model:show="showShareModal"
    :target-type="shareTargetType"
    :target-path="shareTargetPath"
  />

  <!-- Ctrl+K 全文檢索對話框（分享閱讀時範圍限於該分享） -->
  <CommandPalette
    ref="paletteRef"
    v-model:show="showSearchModal"
    :query="activeSearchQuery"
    :anchor="activeSearchAnchor"
    :align-to="searchOrigin === 'desktop-global' ? sidebarRef : null"
    :results="searchHitsQuery.data.value?.items ?? []"
    :loading="searchHitsQuery.isFetching.value"
    :hidden-private-count="searchHitsQuery.data.value?.hiddenPrivateCount ?? 0"
    :scope-label="activeSearchScopeLabel"
    @select="handleSelectSearchHit"
    @request-unlock="requestUnlockWithCallback()"
  />

  <!-- 附件預覽視窗（圖片燈箱 / PDF 內嵌 / 程式碼高亮） -->
  <AttachmentPreviewModal
    v-model:show="showAttachmentModal"
    :attachment="previewAttachment"
    :asset-url="previewUrls.assetUrl"
    :download-url="previewUrls.downloadUrl"
    :raw-text-url="previewUrls.rawTextUrl"
    :allow-external="!session.isDesktop && !session.isMobile"
    :on-copy-image="copyPreviewImage"
  />

  <!-- ONLYOFFICE 文件編輯視窗（docx / xlsx / pptx） -->
  <OfficeEditorModal
    v-model:show="showOfficeModal"
    :note-path="ws.selectedNotePath ?? ''"
    :attachment="officeAttachment"
    :readonly="shareMode"
    :config-loader="shareSrc ? shareSrc.officeConfig : undefined"
  />

  <!-- 桌面版：選擇用哪個本機程式開啟 Office 附件 -->
  <OfficeOpenModal
    v-model:show="showOfficeOpenModal"
    :note-path="ws.selectedNotePath ?? ''"
    :attachment="externalOfficeAttachment"
  />

  <!-- _private 私密筆記區 PIN 解鎖 / 首次設定視窗 -->
  <PrivateUnlockModal
    v-if="session.privateZoneEnabled && !shareMode"
    v-model:show="session.showPrivateUnlockModal"
    :loading="unlockLoading"
    :error-message="unlockError"
    :setup-mode="session.gitMode && !session.privatePinConfigured"
    :warning-text="privateWarningText"
    @submit="handleUnlockSubmit"
    @setup="handlePrivateSetup"
  />

  <!-- 一鍵同步預覽（主路徑） -->
  <SyncPreviewModal
    v-if="isOAuthGitMode"
    v-model:show="showSyncPreview"
    :status="gitStatusQuery.data.value ?? null"
    @refresh-status="gitStatusQuery.refetch()"
    @synced="handleGitSynced"
    @open-advanced="showGitSyncPanel = true"
  />

  <!-- 進階：分步 Fetch / Pull / Commit / Push -->
  <GitSyncPanel
    v-if="isOAuthGitMode"
    v-model:show="showGitSyncPanel"
    :status="gitStatusQuery.data.value ?? null"
    :loading="gitStatusQuery.isFetching.value"
    @refresh-status="gitStatusQuery.refetch()"
    @synced="handleGitSynced"
  />

  <!-- 新增筆記本資料夾對話框 -->
  <Teleport to="body">
    <div
      v-if="showCreateNbModal"
      class="create-nb-mask"
      @mousedown.self="showCreateNbModal = false"
      @keydown="onCreateNotebookKeydown"
    >
      <form class="create-nb-dialog" @submit.prevent="submitCreateNotebook">
        <h3>{{ newNotebookParent ? t('wb.newSubFolder') : t('wb.newNotebookFolder') }}</h3>
        <p v-if="newNotebookParent" class="create-nb-parent">{{ t('wb.createIn', { name: newNotebookParent }) }}</p>
        <input
          ref="notebookNameInput"
          v-model="newNotebookName"
          type="text"
          autocomplete="off"
          :placeholder="newNotebookParent ? t('wb.folderNamePlaceholder') : t('wb.folderPathPlaceholder')"
          @keydown.stop
        />
        <div class="create-nb-actions">
          <button type="button" class="btn btn-ghost" @click="showCreateNbModal = false">{{ t('common.cancel') }}</button>
          <button type="submit" class="btn btn-primary">{{ t('wb.createFolder') }}</button>
        </div>
      </form>
    </div>
  </Teleport>

  <!-- 重新命名筆記本資料夾對話框 -->
  <Teleport to="body">
    <div
      v-if="showRenameNbModal"
      class="create-nb-mask"
      @mousedown.self="showRenameNbModal = false"
      @keydown="onRenameNotebookKeydown"
    >
      <form class="create-nb-dialog" @submit.prevent="submitRenameNotebook">
        <h3>{{ t('wb.renameFolderTitle') }}</h3>
        <p v-if="renameNbTarget" class="create-nb-parent">{{ renameNbTarget.path }}</p>
        <input
          ref="renameNbInput"
          v-model="renameNbName"
          type="text"
          autocomplete="off"
          :placeholder="t('wb.folderNamePlaceholder')"
          @keydown.stop
        />
        <div class="create-nb-actions">
          <button type="button" class="btn btn-ghost" @click="showRenameNbModal = false">{{ t('common.cancel') }}</button>
          <button type="submit" class="btn btn-primary">{{ t('wb.renameFolderAction') }}</button>
        </div>
      </form>
    </div>
  </Teleport>

  <!-- 複選移動：筆記本清單（不用 NSelect：Teleport 遮罩上常整顆空白／下拉被蓋住） -->
  <Teleport to="body">
    <div
      v-if="showBulkMoveModal"
      class="create-nb-mask"
      @mousedown.self="showBulkMoveModal = false"
    >
      <div class="create-nb-dialog bulk-move-dialog" role="dialog" aria-modal="true">
        <h3>{{ t('list.bulkMoveTitle', { count: checkedPaths.length }) }}</h3>
        <p class="create-nb-parent">{{ t('list.bulkMovePrompt') }}</p>
        <div class="bulk-move-list" role="listbox" :aria-label="t('list.bulkMovePrompt')">
          <button
            v-for="opt in bulkMoveNotebookOptions"
            :key="opt.value || '__root__'"
            type="button"
            role="option"
            class="bulk-move-item"
            :class="{ selected: bulkMoveTarget === opt.value }"
            :aria-selected="bulkMoveTarget === opt.value"
            @click="bulkMoveTarget = opt.value"
          >
            {{ opt.label }}
          </button>
        </div>
        <div class="create-nb-actions">
          <button type="button" class="btn btn-ghost" :disabled="bulkMoving" @click="showBulkMoveModal = false">
            {{ t('common.cancel') }}
          </button>
          <button type="button" class="btn btn-primary" :disabled="bulkMoving" @click="confirmBulkMove">
            {{ t('list.bulkMoveConfirm') }}
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
/*
 * 手機頂列：圖示鈕預設只有 28–32px（16px 圖示＋6px×2 內距），是滑鼠用的尺寸。
 * 頂列本身有 48px 高，放大到 36px 不會擠掉任何東西；寬度也只在真的塞不下時
 * 才由 flex 收縮（見下方 348dp 的實測）。44px 在這個寬度會讓兩側撞在一起，
 * 所以取 36px 當折衷，並把品牌圖示在 360dp 以下收起來把空間讓給按鈕。
 */
@media (max-width: 639px) {
  .topbar :deep(button) {
    min-height: 2.25rem;
    min-width: 2.25rem;
  }
  /*
   * 切庫選單雖然也在頂列節點底下，但它自己的選項列要維持 44px（見
   * WorkspaceSwitcher 的 .ws-menu 區塊）；這裡用更高的特異性把它拉回來，
   * 免得被上面那條 36px 蓋掉——兩條規則的先後順序不該決定選項的高度。
   */
  .topbar :deep(.ws-menu button) {
    min-height: 2.75rem;
  }
}
.share-error {
  min-height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
}
.share-error__card {
  width: min(420px, 100%);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 28px 24px;
  border-radius: 14px;
  background: var(--ws-list, #fff);
  border: 1px solid rgba(63, 58, 52, 0.12);
  text-align: center;
  color: var(--ws-text, #2c2824);
}
.share-error__card h2 {
  margin: 4px 0 0;
  font-size: 16px;
  font-weight: 650;
}
.share-error__card p {
  margin: 0;
  font-size: 13px;
}
.share-error__hint {
  color: var(--ws-muted, #78716c);
}
.share-error__card button {
  margin-top: 8px;
  border: 0;
  border-radius: 8px;
  padding: 8px 14px;
  background: #059669;
  color: #fff;
  font-size: 13px;
  cursor: pointer;
}
.create-nb-mask {
  position: fixed;
  inset: 0;
  z-index: 5000;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(20, 16, 12, 0.45);
}
.create-nb-dialog {
  width: min(420px, calc(100vw - 32px));
  padding: 20px;
  border-radius: 14px;
  background: #fff;
  border: 1px solid rgba(63, 58, 52, 0.12);
  box-shadow: 0 24px 70px rgba(20, 16, 12, 0.28);
}
.create-nb-dialog h3 {
  margin: 0 0 12px;
  font-size: 16px;
  color: #2c2824;
}
.create-nb-parent {
  margin: -4px 0 10px;
  font-size: 13px;
  color: #78716c;
  word-break: break-all;
}
.create-nb-dialog input {
  width: 100%;
  box-sizing: border-box;
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid #d6d3d1;
  background: #fafaf9;
  color: #2c2824;
  font-size: 14px;
  outline: none;
}
.create-nb-dialog input:focus {
  border-color: #059669;
}
.create-nb-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 16px;
}
.bulk-move-list {
  max-height: min(42vh, 320px);
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 4px;
  border-radius: 10px;
  border: 1px solid #e7e5e4;
  background: #fafaf9;
}
.bulk-move-item {
  width: 100%;
  margin: 0;
  padding: 10px 12px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: #2c2824;
  font-size: 14px;
  text-align: start;
  cursor: pointer;
  word-break: break-all;
}
.bulk-move-item:hover {
  background: rgba(5, 150, 105, 0.1);
}
.bulk-move-item.selected {
  background: #059669;
  color: #fff;
  font-weight: 600;
}
</style>
