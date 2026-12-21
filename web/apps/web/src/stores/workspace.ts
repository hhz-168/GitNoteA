import { defineStore } from 'pinia'
import { ref, computed, type Ref } from 'vue'
import { useStorage } from '@vueuse/core'
import { t } from '@/i18n'

function workspaceState(persistLastNote: boolean) {
  const selectedNotebook = ref<string>('')
  const selectedTag = ref<string>('')
  const selectedStarred = ref(false)
  const selectedUnsynced = ref(false)
  const selectedNotePath: Ref<string> = persistLastNote
    ? useStorage<string>('webnote_last_note_path', '')
    : ref('')
  const filterText = ref<string>('')
  const sortBy = useStorage<'modified' | 'created' | 'title'>('webnote_sort_by', 'modified')
  const sortDir = useStorage<'asc' | 'desc'>('webnote_sort_dir', 'desc')

  const trashPath = ref('')
  const sidebarCollapsed = useStorage<boolean>('webnote_sidebar_collapsed', false)
  const mobileDrawerOpen = ref(false)
  const mobileShowDetail = ref(false)

  const allSelected = computed(
    () =>
      !trashPath.value &&
      !selectedNotebook.value &&
      !selectedTag.value &&
      !selectedStarred.value &&
      !selectedUnsynced.value
  )

  const listTitle = computed(() => {
    if (trashPath.value) return t('ws.title.trash')
    if (selectedUnsynced.value) return t('ws.title.unsynced')
    if (selectedStarred.value) return t('ws.title.starred')
    if (selectedTag.value) return `#${selectedTag.value}`
    if (selectedNotebook.value) return selectedNotebook.value
    return t('ws.title.allNotes')
  })

  function clearSidebarFilters() {
    selectedNotebook.value = ''
    selectedTag.value = ''
    selectedStarred.value = false
    selectedUnsynced.value = false
  }

  function selectAll() {
    trashPath.value = ''
    clearSidebarFilters()
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  function selectNotebook(path: string) {
    trashPath.value = ''
    clearSidebarFilters()
    selectedNotebook.value = path
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  function selectTag(tag: string) {
    trashPath.value = ''
    const next = selectedTag.value === tag ? '' : tag
    clearSidebarFilters()
    selectedTag.value = next
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  function selectStarred() {
    const next = !selectedStarred.value
    trashPath.value = ''
    clearSidebarFilters()
    selectedStarred.value = next
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  function selectUnsynced() {
    const next = !selectedUnsynced.value
    trashPath.value = ''
    clearSidebarFilters()
    selectedUnsynced.value = next
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  /**
   * 進入垃圾桶前的清單檢視。
   *
   * 返回鍵需要「回到剛剛那個清單」，但 `selectTrash` 會把筆記本／標籤／星號都清掉，
   * 所以要留一份。只在使用者真的離開垃圾桶時還原。
   */
  let viewBeforeTrash: {
    notebook: string
    tag: string
    starred: boolean
    unsynced: boolean
  } | null = null

  function selectTrash(path = '.trash') {
    if (!trashPath.value) {
      viewBeforeTrash = {
        notebook: selectedNotebook.value,
        tag: selectedTag.value,
        starred: selectedStarred.value,
        unsynced: selectedUnsynced.value
      }
    }
    trashPath.value = path
    clearSidebarFilters()
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  /** 離開垃圾桶（返回鍵用）：回到進入垃圾桶前正在看的清單，而不是「全部筆記」。 */
  function leaveTrash() {
    const prev = viewBeforeTrash
    viewBeforeTrash = null
    trashPath.value = ''
    selectedNotebook.value = prev?.notebook ?? ''
    selectedTag.value = prev?.tag ?? ''
    selectedStarred.value = prev?.starred ?? false
    selectedUnsynced.value = prev?.unsynced ?? false
    selectedNotePath.value = ''
    mobileShowDetail.value = false
  }

  function openNote(path: string) {
    selectedNotePath.value = path
    mobileShowDetail.value = Boolean(path)
  }

  function resetForWorkspaceSwitch() {
    trashPath.value = ''
    viewBeforeTrash = null
    clearSidebarFilters()
    selectedNotePath.value = ''
    filterText.value = ''
    mobileDrawerOpen.value = false
    mobileShowDetail.value = false
  }

  return {
    selectedNotebook,
    selectedTag,
    selectedStarred,
    selectedUnsynced,
    selectedNotePath,
    filterText,
    sortBy,
    sortDir,
    trashPath,
    sidebarCollapsed,
    mobileDrawerOpen,
    mobileShowDetail,
    allSelected,
    listTitle,
    selectAll,
    selectNotebook,
    selectTag,
    selectStarred,
    selectUnsynced,
    selectTrash,
    leaveTrash,
    openNote,
    resetForWorkspaceSwitch
  }
}

export const useWorkspaceStore = defineStore('workspace', () => workspaceState(true))

/** 分享閱讀用的獨立狀態：不寫入瀏覽者自己的「上次開啟筆記」 */
export const useShareWorkspaceStore = defineStore('share-workspace', () => workspaceState(false))
