<script setup lang="ts">
import { computed, ref, watch, nextTick, onMounted, onBeforeUnmount } from 'vue'
import { mergeAttributes, type Editor as CoreEditor } from '@tiptap/core'
import { useEditor, EditorContent } from '@tiptap/vue-3'
import StarterKit from '@tiptap/starter-kit'
import { locale, t } from '@webnote/i18n'
import Image from '@tiptap/extension-image'
import Link from '@tiptap/extension-link'
import Placeholder from '@tiptap/extension-placeholder'
import Table from '@tiptap/extension-table'
import TableRow from '@tiptap/extension-table-row'
import TableHeader from '@tiptap/extension-table-header'
import TableCell from '@tiptap/extension-table-cell'
import TaskList from '@tiptap/extension-task-list'
import TaskItem from '@tiptap/extension-task-item'
import CodeBlockLowlight from '@tiptap/extension-code-block-lowlight'
import { Markdown } from 'tiptap-markdown'
import { common, createLowlight } from 'lowlight'
import { NodeSelection, Plugin, TextSelection } from '@tiptap/pm/state'
import { Fragment, Slice, type Node as PMNode } from '@tiptap/pm/model'
import { redo as historyRedo, undo as historyUndo } from '@tiptap/pm/history'
import EditorToolbar from './EditorToolbar.vue'
import {
  rewriteRelativeAssetsToApi,
  restoreApiAssetsToRelative,
  cleanCopiedMarkdown
} from './markdownTransform'
import { ChevronDown, ChevronUp, Copy, X } from 'lucide-vue-next'
import {
  buildCopiedImageRepresentations,
  copyImageToClipboard,
  copyImagesToClipboard
} from './copyImage'
import { styledCopiedHtml } from './copiedHtml'
import { cleanPastedHtml } from './pasteHtml'
import {
  SearchHighlight,
  applySearchHighlight,
  getSearchNav,
  normalizeSearchTerms,
  revealSourceMatch,
  sourceMatchRanges,
  stepSearchMatch,
  type SearchNavState
} from './searchHighlight'
import { loadScrollPosition, saveScrollPosition, scrollMemoryKey } from './scrollMemory'

export interface UploadedAssetResult {
  name: string
  relPath: string
  kind: 'image' | 'pdf' | 'code' | 'office' | 'other'
}

const props = withDefaults(
  defineProps<{
    modelValue: string
    /** 用於切換不同筆記時重置內部歷史紀錄而不誤觸 dirty */
    noteKey?: string
    readonly?: boolean
    placeholder?: string
    /** 從全文搜尋帶入的關鍵字：內容中標黃，並捲動到第一個符合處 */
    searchTerms?: string[]
    /** 閱讀位置記憶的作用域（工作區／分享識別），避免不同來源的同路徑筆記互相覆蓋 */
    scrollScope?: string
    /** 目前內容的指紋；內容大改時會放棄舊的閱讀位置 */
    scrollEtag?: string
    resolveAssetUrl?: (relPath: string) => string
    onUploadAsset?: (file: File) => Promise<UploadedAssetResult>
    onImportRemoteImage?: (url: string) => Promise<UploadedAssetResult>
    /** 行動殼層：插入圖片先選拍照／相簿／檔案 */
    mobileUploadChooser?: boolean
  }>(),
  {
    noteKey: '',
    searchTerms: () => [],
    readonly: false,
    scrollScope: '',
    scrollEtag: '',
    /** 空字串＝用語系文案（見下方 Placeholder.configure） */
    placeholder: '',
    mobileUploadChooser: false
  }
)

const emit = defineEmits<{
  (e: 'update:modelValue', md: string): void
  (e: 'open-attachment', relPath: string): void
}>()

/**
 * 燈箱／預覽請求的去重窗。
 *
 * `handleClick`（ProseMirror 的滑鼠路徑）與原生 `click`（觸控路徑）會針對同一次點擊
 * 各觸發一次，用「同一個 relPath＋極短時間內只送一次」擋掉重複開啟。
 */
let lastAttachmentEmit = { rel: '', at: 0 }
function emitOpenAttachment(relPath: string): void {
  const now = Date.now()
  if (lastAttachmentEmit.rel === relPath && now - lastAttachmentEmit.at < 700) return
  lastAttachmentEmit = { rel: relPath, at: now }
  // 預覽燈箱不是編輯：把焦點移出 contenteditable，否則行動端會一併彈出 IME。
  try {
    editor.value?.commands.blur()
  } catch {
    // editor 尚未就緒時忽略
  }
  const active = document.activeElement
  if (active instanceof HTMLElement && active !== document.body) active.blur()
  emit('open-attachment', relPath)
}

const lowlight = createLowlight(common)

/** prosemirror-markdown 的序列化狀態（只宣告用到的部分，避免額外型別依賴） */
interface MarkdownSerializeState {
  esc: (text: string) => string
  write: (text: string) => void
  closeBlock: (node: unknown) => void
}

/** tiptap-markdown 掛在 editor.storage.markdown 上的序列化器（只宣告用到的部分） */
interface MarkdownStorage {
  serializer?: { serialize: (content: Fragment) => string }
}

interface MarkdownSerializeNode {
  attrs: { src: string; alt?: string | null; title?: string | null }
}

/**
 * 圖片序列化補丁：prosemirror-markdown 預設的 image 序列化寫完不會 closeBlock，
 * 導致相鄰兩張圖片在 Markdown 裡沒有任何分隔而黏成同一行（看起來像後一張蓋掉前一張）。
 * 這裡補上 closeBlock，讓每張圖各自獨立成段。
 */
const ImageNode = Image.extend({
  // 區塊圖片不要被點選成 NodeSelection：一旦圖片整顆被選中，接著打字或按 Enter
  // 就會把整張圖 replace 掉。圖片只作為預覽入口，游標改放在前後段落。
  selectable: false,
  renderHTML({ HTMLAttributes }) {
    const attrs = { ...HTMLAttributes }
    // 自家附件 API 有 CORS（反射 Origin）：加 crossorigin 讓複製圖片的
    // canvas 備援不被污染。外部熱連結不加，免得沒 CORS 的圖站直接載入失敗。
    if (typeof attrs.src === 'string' && attrs.src.includes('/assets?')) {
      attrs.crossorigin = 'anonymous'
    }
    return ['img', mergeAttributes(this.options.HTMLAttributes, attrs)]
  },
  addStorage() {
    return {
      markdown: {
        serialize(state: MarkdownSerializeState, node: MarkdownSerializeNode) {
          const alt = state.esc(node.attrs.alt || '')
          const src = node.attrs.src.replace(/[()]/g, '\\$&')
          const title = node.attrs.title ? ` "${node.attrs.title.replace(/"/g, '\\"')}"` : ''
          state.write(`![${alt}](${src}${title})`)
          state.closeBlock(node)
        }
      }
    }
  },
  addKeyboardShortcuts() {
    // 若仍以鍵盤選取了圖片，Enter／方向鍵改用「在圖片後開新段落」而不是覆蓋圖片。
    const moveAfterImage = () => {
      const view = this.editor.view
      const { selection, schema } = view.state
      if (!(selection instanceof NodeSelection) || selection.node.type.name !== this.name) return false
      const at = selection.to
      const tr = view.state.tr.insert(at, schema.nodes.paragraph.create())
      tr.setSelection(TextSelection.create(tr.doc, at + 1))
      view.dispatch(tr.scrollIntoView())
      return true
    }
    return {
      Enter: moveAfterImage,
      ArrowDown: moveAfterImage,
      ArrowRight: moveAfterImage
    }
  },
  addProseMirrorPlugins() {
    return [
      new Plugin({
        // 文件結尾若是圖片（區塊節點），補一個空段落，讓使用者永遠有地方可以接在圖後面寫字。
        appendTransaction(_transactions, _oldState, newState) {
          const last = newState.doc.lastChild
          if (last && last.type.name === 'image') {
            return newState.tr.insert(
              newState.doc.content.size,
              newState.schema.nodes.paragraph.create()
            )
          }
          return null
        }
      })
    ]
  }
})

const mode = ref<'wysiwyg' | 'source'>('wysiwyg')
const uploading = ref(false)
const rawSource = ref(props.modelValue)
let isSyncingFromProp = false

// ── 複製圖片 ─────────────────────────────────────────────────
// 右鍵圖片選單，或選取範圍只有一張圖時 Ctrl+C：剪貼簿放圖片本體（PNG），
// 貼到聊天／Word 是圖，貼回 GitNote 會匯入目前筆記的 attachments。
interface ImageMenuState {
  x: number
  y: number
  src: string
  alt: string
}
const imageMenu = ref<ImageMenuState | null>(null)
const copyToast = ref<{ text: string; ok: boolean } | null>(null)
let copyToastTimer = 0

function showCopyToast(text: string, ok = true) {
  copyToast.value = { text, ok }
  window.clearTimeout(copyToastTimer)
  copyToastTimer = window.setTimeout(() => {
    copyToast.value = null
  }, 2200)
}

async function copyImage(
  src: string,
  alt: string,
  representations?: { markdown: string; html: string }
): Promise<boolean> {
  const rel = extractRelFromAttr(src)
  // 文字格式只放相對路徑／外部網址，帶 token 的附件 API 網址絕不進剪貼簿
  const safeSrc = rel ?? (src.includes('/assets?') ? null : src)
  try {
    await copyImageToClipboard(
      src,
      representations ?? (safeSrc ? buildCopiedImageRepresentations(safeSrc, alt) : undefined)
    )
    showCopyToast(t('editor.imageCopied'))
    return true
  } catch (err) {
    console.error('copyImage failed', err)
    const detail = err instanceof Error ? `${err.name}: ${err.message}` : String(err)
    showCopyToast(`${t('editor.copyImageFailed')}（${detail}）`, false)
    return false
  }
}

function closeImageMenu() {
  imageMenu.value = null
}

function openImageMenuAt(clientX: number, clientY: number, img: HTMLImageElement) {
  imageMenu.value = {
    x: Math.max(8, Math.min(clientX, window.innerWidth - 196)),
    y: Math.max(8, Math.min(clientY, window.innerHeight - 64)),
    src: img.getAttribute('src') ?? '',
    alt: img.getAttribute('alt') ?? ''
  }
}

// iOS WKWebView 不把長按合成 contextmenu：自製長按計時開啟同一個選單。
// 移動或放開就取消；觸發後選單開啟中，放開手指的 trailing click 由
// onEditorNativeClick 吞掉，不會誤開燈箱（Android 長按同理）。
let longPressTimer = 0
function cancelLongPress() {
  window.clearTimeout(longPressTimer)
  longPressTimer = 0
}
function startLongPress(event: TouchEvent) {
  const target = event.target as HTMLElement | null
  if (target?.tagName !== 'IMG' || event.touches.length !== 1) return
  const touch = event.touches[0]
  const img = target as HTMLImageElement
  cancelLongPress()
  longPressTimer = window.setTimeout(() => {
    longPressTimer = 0
    openImageMenuAt(touch.clientX, touch.clientY, img)
  }, 500)
}

async function onImageMenuCopy() {
  const menu = imageMenu.value
  closeImageMenu()
  if (menu) await copyImage(menu.src, menu.alt)
}

/** 選取範圍內的圖片清單 */
function imagesInSlice(slice: Slice): Array<{ src: string; alt: string }> {
  const images: Array<{ src: string; alt: string }> = []
  slice.content.descendants((node) => {
    if (node.type.name === 'image') {
      images.push({ src: String(node.attrs.src ?? ''), alt: String(node.attrs.alt ?? '') })
    }
    return true
  })
  return images
}

/**
 * 選取內有圖片時，把圖片複製到剪貼簿（文字格式是整段選取的
 * Markdown/HTML，附件網址已還原相對路徑；多圖時 HTML 內嵌全部圖片）。
 * 回傳複製結果 Promise；選取內沒圖回傳 false 走一般複製。
 */
function tryCopyImages(
  view: { serializeForClipboard: (slice: Slice) => { dom: HTMLElement; text: string } },
  slice: Slice
): Promise<boolean> | false {
  const images = imagesInSlice(slice).filter((img) => img.src)
  if (images.length === 0) return false
  const { dom, text } = view.serializeForClipboard(slice)
  const representations = { markdown: text, html: styledCopiedHtml(dom) }
  return (async () => {
    try {
      await copyImagesToClipboard(
        images.map((img) => img.src),
        representations
      )
      showCopyToast(t('editor.imageCopied'))
      return true
    } catch (err) {
      console.error('copyImages failed', err)
      const detail = err instanceof Error ? `${err.name}: ${err.message}` : String(err)
      showCopyToast(`${t('editor.copyImageFailed')}（${detail}）`, false)
      return false
    }
  })()
}

function getMarkdownFromEditor(ed: CoreEditor): string {
  const storage = ed.storage as Record<string, { getMarkdown?: () => string }>
  const rawMd = storage.markdown?.getMarkdown?.() ?? ''
  return restoreApiAssetsToRelative(rawMd)
}

/**
 * 改寫 slice 內圖片 src 與連結 href 的網址（複製／貼上共用）。
 * 編輯器內的附件網址是後端 API URL，query 帶著 auth token 與 private token；
 * 複製出去必須還原成相對路徑 attachments/…，否則貼到任何地方都外洩 token。
 * 貼回編輯器時再把相對路徑解析回 API URL 才能顯示（存檔仍還原成相對路徑）。
 */
function mapSliceAssetUrls(slice: Slice, mapUrl: (url: string) => string): Slice {
  const mapFragment = (fragment: Fragment): Fragment => {
    const nodes: PMNode[] = []
    fragment.forEach((node) => {
      const marks = node.marks.map((mark) => {
        if (mark.type.name !== 'link' || typeof mark.attrs.href !== 'string') return mark
        const href = mapUrl(mark.attrs.href)
        return href === mark.attrs.href ? mark : mark.type.create({ ...mark.attrs, href })
      })
      let next = node
      if (node.type.name === 'image' && typeof node.attrs.src === 'string') {
        const src = mapUrl(node.attrs.src)
        if (src !== node.attrs.src) {
          next = node.type.create({ ...node.attrs, src }, node.content, marks)
        }
      }
      if (next === node && node.content.size > 0) next = node.copy(mapFragment(node.content))
      if (marks.some((mark, i) => mark !== node.marks[i])) next = next.mark(marks)
      nodes.push(next)
    })
    return Fragment.fromArray(nodes)
  }
  return new Slice(mapFragment(slice.content), slice.openStart, slice.openEnd)
}

const editor = useEditor({
  editable: !props.readonly,
  content: rewriteRelativeAssetsToApi(props.modelValue, props.resolveAssetUrl),
  extensions: [
    StarterKit.configure({
      codeBlock: false
    }),
    CodeBlockLowlight.configure({
      lowlight
    }),
    ImageNode.configure({
      inline: false,
      allowBase64: false
    }),
    Link.configure({
      openOnClick: false,
      autolink: true
    }),
    Placeholder.configure({
      // 傳函式而不是字串：TiTIP 每次重算 decoration 都會呼叫，切換語系後
      // 空筆記的提示字才會跟著換（見下方的 locale watch）。
      placeholder: () => props.placeholder || t('editor.placeholder')
    }),
    SearchHighlight,
    Table.configure({
      resizable: true
    }),
    TableRow,
    TableHeader,
    TableCell,
    TaskList,
    TaskItem.configure({
      nested: true
    }),
    Markdown.configure({
      html: true,
      tightLists: true,
      transformPastedText: true,
      transformCopiedText: true,
      breaks: true
    })
  ],
  editorProps: {
    attributes: {
      class: 'webnote-prose outline-none min-h-[60vh] px-6 py-5 max-w-4xl mx-auto'
    },
    // 複製文字走 Markdown 序列化（transformCopiedText），但裸網址會被寫成 <網址>；
    // 畫面上看到的是裸網址，剪貼簿就給裸網址，貼到瀏覽器／聊天／終端機才不會多出 <>。
    // editorProps 的 prop 優先於 tiptap-markdown 的 plugin（ProseMirror someProp 先查 view props）。
    clipboardTextSerializer(slice) {
      const storage = editor.value?.storage as Record<string, MarkdownStorage> | undefined
      const serializer = storage?.markdown?.serializer
      if (!serializer) return slice.content.textBetween(0, slice.content.size, '\n\n')
      return cleanCopiedMarkdown(restoreApiAssetsToRelative(serializer.serialize(slice.content)))
    },
    // 複製／拖曳出去前，附件 API 網址（含 token）還原成相對路徑，文字與 HTML 兩種格式都不外洩
    transformCopied(slice) {
      return mapSliceAssetUrls(slice, (url) => extractRelFromAttr(url) ?? url)
    },
    // 貼回編輯器時，相對附件路徑解析回 API URL 才能顯示；存檔時仍還原成相對路徑
    transformPasted(slice) {
      const resolve = props.resolveAssetUrl
      if (!resolve) return slice
      return mapSliceAssetUrls(slice, (url) => {
        const rel = extractRelFromAttr(url)
        return rel ? resolve(rel) : url
      })
    },
    handleDOMEvents: {
      // 右鍵圖片：自訂選單「複製圖片」（瀏覽器原生選單在 Tauri 殼層不一定有）
      contextmenu(_view, event) {
        const target = event.target as HTMLElement | null
        if (target?.tagName !== 'IMG') return false
        event.preventDefault()
        cancelLongPress()
        openImageMenuAt(event.clientX, event.clientY, target as HTMLImageElement)
        return true
      },
      touchstart(_view, event) {
        startLongPress(event)
        return false
      },
      touchmove() {
        cancelLongPress()
        return false
      },
      touchend() {
        cancelLongPress()
        return false
      },
      touchcancel() {
        cancelLongPress()
        return false
      },
      // 選取範圍內有圖片時，Ctrl+C 複製圖片本體（可帶前後文字，多圖 HTML 內嵌全部）
      copy(view, event) {
        if (tryCopyImages(view, view.state.selection.content())) {
          event.preventDefault()
          return true
        }
        // 同步 setData 寫入（HTML 加 inline style 貼 Gmail/Word 不散版），
        // 不走非同步 ClipboardItem，避免寫入失敗時複製整個遺失。
        const slice = view.state.selection.content()
        if (slice.size === 0 || !event.clipboardData) return false
        const { dom, text } = view.serializeForClipboard(slice)
        event.clipboardData.setData('text/plain', text)
        event.clipboardData.setData('text/html', styledCopiedHtml(dom))
        event.preventDefault()
        return true
      },
      cut(view, event) {
        if (!view.editable) return false
        const copying = tryCopyImages(view, view.state.selection.content())
        if (!copying) {
          const slice = view.state.selection.content()
          if (slice.size === 0 || !event.clipboardData) return false
          const { dom, text } = view.serializeForClipboard(slice)
          event.clipboardData.setData('text/plain', text)
          event.clipboardData.setData('text/html', styledCopiedHtml(dom))
          event.preventDefault()
          view.dispatch(view.state.tr.deleteSelection())
          return true
        }
        event.preventDefault()
        // 複製是非同步的：成功才刪除，失敗時內容原地保留（不會剪了卻貼不回來）
        const { from, to } = view.state.selection
        void copying.then((ok) => {
          if (!ok || !view.editable) return
          const sel = view.state.selection
          if (sel.from === from && sel.to === to) view.dispatch(view.state.tr.deleteSelection())
        })
        return true
      },
      // 點圖片／附件連結不要讓編輯器搶焦點（否則 iOS／Android 會先彈出鍵盤再開燈箱）
      mousedown(_view, event) {
        const target = event.target as HTMLElement | null
        if (!target) return false
        if (target.tagName === 'IMG') {
          event.preventDefault()
          return true
        }
        const anchor = target.closest('a')
        if (anchor) {
          const href = anchor.getAttribute('href') ?? ''
          if (extractRelFromAttr(href)) {
            event.preventDefault()
            return true
          }
        }
        return false
      }
    },
    handleKeyDown(view, event) {
      // 明確支援 Ctrl+Z／Cmd+Z（復原）與 Ctrl+Shift+Z／Ctrl+Y／Cmd+Shift+Z（重做）。
      // macOS 的 WebView 預設只把 Cmd+Z 交給編輯器，Ctrl+Z 會被吞掉。
      const mod = event.ctrlKey || event.metaKey
      if (!mod || event.altKey) return false
      const key = event.key.toLowerCase()
      if (key === 'z') {
        event.preventDefault()
        if (event.shiftKey) historyRedo(view.state, view.dispatch)
        else historyUndo(view.state, view.dispatch)
        return true
      }
      if (key === 'y') {
        event.preventDefault()
        historyRedo(view.state, view.dispatch)
        return true
      }
      return false
    },
    handleTextInput(view, _from, _to, text) {
      // 圖片被 NodeSelection 選中時，打字不要取代圖片，改成在圖片後新增段落並寫入文字。
      const { selection } = view.state
      if (selection instanceof NodeSelection && selection.node.type.name === 'image') {
        const at = selection.to
        const para = view.state.schema.nodes.paragraph.create()
        const tr = view.state.tr.insert(at, para)
        if (text) {
          tr.insertText(text, at + 1, at + 1)
          tr.setSelection(TextSelection.create(tr.doc, at + 1 + text.length))
        } else {
          tr.setSelection(TextSelection.create(tr.doc, at + 1))
        }
        view.dispatch(tr.scrollIntoView())
        return true
      }
      return false
    },
    handleClick(_view, _pos, event) {
      const target = event.target as HTMLElement | null
      // 點擊圖片直接觸發燈箱預覽
      if (target?.tagName === 'IMG') {
        const src = (target as HTMLImageElement).getAttribute('src') ?? ''
        const rel = extractRelFromAttr(src)
        if (rel) {
          event.preventDefault()
          emitOpenAttachment(rel)
          return true
        }
      }
      // 點擊相對路徑附件連結（如 PDF 或程式碼）觸發內嵌預覽視窗
      const anchor = target?.closest('a') as HTMLAnchorElement | null
      if (anchor) {
        const href = anchor.getAttribute('href') ?? ''
        const rel = extractRelFromAttr(href)
        if (rel) {
          event.preventDefault()
          emitOpenAttachment(rel)
          return true
        }
        if (href.startsWith('http://') || href.startsWith('https://')) {
          window.open(href, '_blank', 'noopener')
          return true
        }
      }
      return false
    },
    handlePaste(_view, event) {
      // iOS 相簿複製等情境圖片只在 items 裡、files 為空，兩邊都收並去重
      const fileList = collectClipboardFiles(event.clipboardData)
      const files = fileList.length > 0 ? fileList : null
      if (files && props.onUploadAsset) {
        event.preventDefault()
        // 剪貼簿同時有文字與圖片（例如從另一篇筆記複製文字+圖）時兩個都要貼進來，
        // 不能只上傳圖片把文字丟掉。
        const text = event.clipboardData?.getData('text/plain') ?? ''
        const html = event.clipboardData?.getData('text/html') ?? ''
        void pasteFilesWithText(files, text, html)
        return true
      }
      // 從網頁貼上 HTML：先正規化成語意結構再插入，避免巢狀 div/版面表格散成一團
      const html = event.clipboardData?.getData('text/html') ?? ''
      const ed = editor.value
      if (html && /<[a-z][\s\S]*>/i.test(html) && mode.value === 'wysiwyg' && ed && !props.readonly) {
        event.preventDefault()
        ed.view.pasteHTML(cleanPastedHtml(html))
        window.setTimeout(() => {
          void localizeRemoteImages()
        }, 30)
        return true
      }
      window.setTimeout(() => {
        void localizeRemoteImages()
      }, 30)
      return false
    },
    handleDrop(_view, event, _slice, moved) {
      if (!moved && event.dataTransfer?.files && event.dataTransfer.files.length > 0 && props.onUploadAsset) {
        event.preventDefault()
        void uploadAndInsertFiles(event.dataTransfer.files)
        return true
      }
      return false
    }
  },
  onUpdate({ editor: ed }) {
    if (isSyncingFromProp) return
    const md = getMarkdownFromEditor(ed)
    rawSource.value = md
    emit('update:modelValue', md)
    scheduleTableHints()
    refreshRichSearchNav(ed)
  },
  onCreate() {
    window.setTimeout(() => {
      void localizeRemoteImages()
    }, 0)
    scheduleTableHints()
  }
})

function extractRelFromAttr(urlOrPath: string): string | null {
  if (!urlOrPath) return null
  if (urlOrPath.startsWith('attachments/') || urlOrPath.startsWith('./attachments/')) {
    return urlOrPath.replace(/^\.\//, '')
  }
  if (urlOrPath.includes('/assets?')) {
    try {
      const qIdx = urlOrPath.indexOf('?')
      const params = new URLSearchParams(urlOrPath.slice(qIdx + 1))
      return params.get('file')
    } catch {
      return null
    }
  }
  return null
}

let localizeGen = 0

function collectImageSources(markdown: string): string[] {
  const segments = markdown.split(/(```[\s\S]*?```)/g)
  const found = new Set<string>()
  const patterns = [
    /!\[[^\]]*\]\((https?:\/\/[^)\s]+)\)/g,
    /!\[[^\]]*\]\((data:image\/[a-z0-9.+-]+;base64,[^)\s]+)\)/gi,
    /<img\b[^>]*\bsrc=["'](https?:\/\/[^"']+)["']/gi,
    /<img\b[^>]*\bsrc=["'](data:image\/[^"']+)["']/gi
  ]
  for (let i = 0; i < segments.length; i += 2) {
    const seg = segments[i] ?? ''
    for (const pattern of patterns) {
      pattern.lastIndex = 0
      for (const match of seg.matchAll(pattern)) {
        if (match[1]) found.add(match[1])
      }
    }
  }
  return [...found]
}

function replaceImageSource(markdown: string, url: string, relPath: string): string {
  const segments = markdown.split(/(```[\s\S]*?```)/g)
  return segments
    .map((seg, idx) => {
      if (idx % 2 === 1) return seg
      return seg
        .split(`](${url})`)
        .join(`](${relPath})`)
        .split(`src="${url}"`)
        .join(`src="${relPath}"`)
        .split(`src='${url}'`)
        .join(`src='${relPath}'`)
    })
    .join('')
}

function dataUrlToFile(dataUrl: string): File {
  const match = /^data:(image\/[a-z0-9.+-]+);base64,([a-z0-9+/=\s]+)$/i.exec(dataUrl)
  if (!match) throw new Error(t('editor.notImage'))
  const mime = match[1].toLowerCase()
  const binary = atob(match[2].replace(/\s/g, ''))
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i += 1) bytes[i] = binary.charCodeAt(i)
  const subtype = mime.split('/')[1] ?? 'png'
  const ext = subtype === 'jpeg' ? 'jpg' : subtype
  return new File([bytes], `pasted.${ext}`, { type: mime })
}

async function localizeRemoteImages() {
  const gen = ++localizeGen
  if (!editor.value || props.readonly) return
  const source = rawSource.value
  const urls = collectImageSources(source).filter((url) =>
    url.startsWith('data:') ? Boolean(props.onUploadAsset) : Boolean(props.onImportRemoteImage)
  )
  if (urls.length === 0) return

  uploading.value = true
  try {
    const replacements = new Map<string, string>()
    let cursor = 0
    async function worker() {
      while (cursor < urls.length) {
        const url = urls[cursor]
        cursor += 1
        if (!url || gen !== localizeGen) return
        try {
          const uploaded = url.startsWith('data:')
            ? await props.onUploadAsset!(dataUrlToFile(url))
            : await props.onImportRemoteImage!(url)
          replacements.set(url, uploaded.relPath)
        } catch {
          // 單張失敗就保留原來的網址
        }
      }
    }
    const workers = Math.min(3, urls.length)
    await Promise.all(Array.from({ length: workers }, () => worker()))
    if (gen !== localizeGen || replacements.size === 0 || !editor.value) return

    let next = source
    for (const [url, relPath] of replacements) {
      next = replaceImageSource(next, url, relPath)
    }
    if (next === source) return
    rawSource.value = next
    isSyncingFromProp = true
    editor.value.commands.setContent(rewriteRelativeAssetsToApi(next, props.resolveAssetUrl), false)
    isSyncingFromProp = false
    emit('update:modelValue', next)
  } finally {
    if (gen === localizeGen) uploading.value = false
  }
}

/** 剪貼簿檔案清單：files 為主，items.getAsFile() 補齊（iOS 相簿複製等情境） */
function collectClipboardFiles(data: DataTransfer | null): File[] {
  if (!data) return []
  const files = Array.from(data.files)
  const seen = new Set(files.map((f) => `${f.name}:${f.size}:${f.type}`))
  for (const item of Array.from(data.items)) {
    if (item.kind !== 'file') continue
    const file = item.getAsFile()
    if (!file) continue
    const key = `${file.name}:${file.size}:${file.type}`
    if (seen.has(key)) continue
    seen.add(key)
    files.push(file)
  }
  return files
}

/**
 * 貼上「文字＋檔案」混合剪貼簿：檔案先上傳成目前筆記的附件，
 * 再把文字內容連同圖片一起插入，順序與格式盡量保留。
 * 只有圖片、沒有實質文字時走原本的 uploadAndInsertFiles。
 */
async function pasteFilesWithText(files: File[], text: string, html: string) {
  if (!props.onUploadAsset) return
  const textWithoutImages = text.replace(/!\[[^\]]*\]\([^)]*\)/g, '').trim()
  const htmlText = html
    ? (new DOMParser().parseFromString(html, 'text/html').body.textContent ?? '').trim()
    : ''
  if (!textWithoutImages && !htmlText) {
    await uploadAndInsertFiles(files)
    return
  }
  // 綁定貼上當下的筆記：上傳期間切換筆記就中止，內容不能寫進錯誤的筆記
  const startNoteKey = props.noteKey
  const noteChanged = () => props.noteKey !== startNoteKey
  uploading.value = true
  let inserted = false
  try {
    const uploadedImages: Array<{ name: string; relPath: string; resolvedUrl: string }> = []
    const uploadedOthers: Array<{ name: string; relPath: string; resolvedUrl: string }> = []
    for (const file of Array.from(files)) {
      if (noteChanged()) throw new Error('note-changed')
      const uploaded = await props.onUploadAsset(file)
      const entry = {
        name: uploaded.name,
        relPath: uploaded.relPath,
        resolvedUrl: props.resolveAssetUrl ? props.resolveAssetUrl(uploaded.relPath) : uploaded.relPath
      }
      if (uploaded.kind === 'image') uploadedImages.push(entry)
      else uploadedOthers.push(entry)
    }
    if (noteChanged()) throw new Error('note-changed')
    const ed = editor.value
    if (mode.value === 'wysiwyg' && ed) {
      // HTML 同時有文字與圖片才走 HTML 分支；文字只在 text/plain 時走 Markdown 分支，
      // 避免任一邊的文字被丟掉。
      if (html && htmlText && /<img[\s>]/i.test(html)) {
        // 用 HTML 插入保留順序與格式；img src 換成剛上傳附件的網址（存檔會還原相對路徑）
        const doc = new DOMParser().parseFromString(html, 'text/html')
        const imgs = Array.from(doc.querySelectorAll('img'))
        for (let i = 0; i < imgs.length; i += 1) {
          const img = imgs[i]
          const up = uploadedImages[i]
          if (up) {
            img.setAttribute('src', up.resolvedUrl)
            img.removeAttribute('crossorigin')
            continue
          }
          const src = img.getAttribute('src') ?? ''
          if (/^data:image\//i.test(src)) {
            // 多圖複製時第 2 張起只在 HTML 裡以 data URI 存在；
            // 編輯器 allowBase64=false，pasteHTML 會把 data URI 圖片丟掉，
            // 所以插入前先上傳成附件再換網址。
            if (noteChanged()) throw new Error('note-changed')
            try {
              const uploaded = await props.onUploadAsset(dataUrlToFile(src))
              img.setAttribute(
                'src',
                props.resolveAssetUrl ? props.resolveAssetUrl(uploaded.relPath) : uploaded.relPath
              )
              img.removeAttribute('crossorigin')
            } catch (err) {
              if (err instanceof Error && err.message === 'note-changed') throw err
              console.error('paste data-uri image upload failed', err)
              img.remove()
            }
            continue
          }
          // 沒有對應上傳檔的圖：相對路徑在這篇筆記不存在，直接移除避免破圖存進筆記；
          // 遠端圖保留，插入後由 localizeRemoteImages 本地化成附件。
          if (!/^https?:/i.test(src)) img.remove()
        }
        for (const up of uploadedImages.slice(imgs.length)) {
          const img = doc.createElement('img')
          img.setAttribute('src', up.resolvedUrl)
          img.setAttribute('alt', up.name)
          doc.body.appendChild(img)
        }
        for (const up of uploadedOthers) {
          const a = doc.createElement('a')
          a.setAttribute('href', up.resolvedUrl)
          a.textContent = up.name
          const para = doc.createElement('p')
          para.appendChild(a)
          doc.body.appendChild(para)
        }
        ed.view.pasteHTML(cleanPastedHtml(doc.body.innerHTML))
        ed.commands.focus()
        inserted = true
        window.setTimeout(() => void localizeRemoteImages(), 30)
        return
      }
      // 用 Markdown 文字插入，圖片語法換成上傳後的附件；
      // 文字只在 HTML 時用 HTML 的純文字內容，兩邊都不丟。
      const effectiveText = textWithoutImages ? text : htmlText
      let idx = 0
      let md = effectiveText.replace(/!\[[^\]]*\]\([^)]*\)/g, (match) => {
        const up = uploadedImages[idx++]
        return up ? `![${up.name}](${up.resolvedUrl})` : match
      })
      for (const up of uploadedImages.slice(idx)) md += `\n\n![${up.name}](${up.resolvedUrl})`
      for (const up of uploadedOthers) md += `\n\n[${up.name}](${up.resolvedUrl})`
      ed.chain().focus().insertContent(md).run()
      inserted = true
      return
    }
    // 原始碼模式：文字照貼，圖片補相對路徑 Markdown
    let idx = 0
    let md = text.replace(/!\[[^\]]*\]\([^)]*\)/g, (match) => {
      const up = uploadedImages[idx++]
      return up ? `![${up.name}](${up.relPath})` : match
    })
    for (const up of uploadedImages.slice(idx)) md += `\n\n![${up.name}](${up.relPath})`
    for (const up of uploadedOthers) md += `\n\n[${up.name}](${up.relPath})`
    rawSource.value += md
    emit('update:modelValue', rawSource.value)
    inserted = true
  } catch (err) {
    console.error('pasteFilesWithText failed', err)
    if (err instanceof Error && err.message === 'note-changed') {
      showCopyToast(t('editor.pasteAbortedNoteChanged'), false)
    } else {
      showCopyToast(t('editor.pasteFailed'), false)
      // 上傳失敗至少把文字貼進去，不要整包靜默遺失
      const fallbackText = textWithoutImages ? text : htmlText
      if (!inserted && fallbackText && !noteChanged() && mode.value === 'wysiwyg' && editor.value) {
        editor.value.chain().focus().insertContent(fallbackText).run()
      }
    }
  } finally {
    uploading.value = false
  }
}

async function uploadAndInsertFiles(files: FileList | File[]) {
  if (!props.onUploadAsset) return
  const startNoteKey = props.noteKey
  uploading.value = true
  try {
    for (const file of Array.from(files)) {
      // 上傳期間切換筆記：剩下的不要上傳/插入到錯誤的筆記
      if (props.noteKey !== startNoteKey) {
        showCopyToast(t('editor.pasteAbortedNoteChanged'), false)
        return
      }
      const uploaded = await props.onUploadAsset(file)
      if (props.noteKey !== startNoteKey) {
        showCopyToast(t('editor.pasteAbortedNoteChanged'), false)
        return
      }
      const resolvedUrl = props.resolveAssetUrl
        ? props.resolveAssetUrl(uploaded.relPath)
        : uploaded.relPath

      if (mode.value === 'wysiwyg' && editor.value) {
        const ed = editor.value
        // 每個附件各自成為一個獨立區塊，多檔貼上時不會黏在同一行。
        // 必須插入 ProseMirror 節點（JSON）而非 HTML 字串：tiptap-markdown 覆寫了 insertContentAt，
        // 字串會先被 markdown-it 解析，相鄰的 <p> 會被合併成同一段；JSON 則由 parser 原樣放行。
        // 注意：本專案的 image 是 block 節點，不能再包進 paragraph。
        const linkNode = {
          type: 'paragraph',
          content: [
            {
              type: 'text',
              text: uploaded.name,
              marks: [{ type: 'link', attrs: { href: resolvedUrl } }]
            }
          ]
        }
        if (uploaded.kind === 'image') {
          // 圖片後面直接補一個段落並把游標放進去：上傳完就能立刻在圖下方打字，
          // 不會停在「圖片節點被選中」的狀態而讓下一次打字把圖覆蓋掉。
          // 用 tiptap 的 insertContent（JSON）而非手動 replaceRangeWith：空筆記時游標在
          // 空 paragraph 內，直接 replace 區塊節點會失敗導致圖片不出現。
          ed.chain()
            .focus()
            .insertContent([
              { type: 'image', attrs: { src: resolvedUrl, alt: uploaded.name } },
              { type: 'paragraph' }
            ])
            .run()
        } else {
          ed.chain().focus().insertContent(linkNode).run()
        }
      } else {
        // 原始碼模式直接插入標準相對路徑 Markdown
        const snippet =
          uploaded.kind === 'image'
            ? `\n![](${uploaded.relPath})\n`
            : `\n[${uploaded.name}](${uploaded.relPath})\n`
        rawSource.value += snippet
        emit('update:modelValue', rawSource.value)
      }
    }
  } finally {
    uploading.value = false
  }
}

function handleModeChange(nextMode: 'wysiwyg' | 'source') {
  if (nextMode === mode.value) return
  // 切換模式時把閱讀位置按比例帶過去，避免畫面跳回頂端
  const prev = activeScroller()
  const prevMax = prev ? prev.scrollHeight - prev.clientHeight : 0
  const prevRatio = prev && prevMax > 0 ? prev.scrollTop / prevMax : 0
  if (nextMode === 'source' && editor.value) {
    rawSource.value = getMarkdownFromEditor(editor.value)
  } else if (nextMode === 'wysiwyg' && editor.value) {
    isSyncingFromProp = true
    editor.value.commands.setContent(
      rewriteRelativeAssetsToApi(rawSource.value, props.resolveAssetUrl),
      false
    )
    isSyncingFromProp = false
  }
  mode.value = nextMode
  // 下一個 tick 容器才會換成新的 scroller，屆時依比例還原位置
  void nextTick(() => {
    const el = activeScroller()
    if (!el) return
    const max = el.scrollHeight - el.clientHeight
    el.scrollTop = max > 0 ? prevRatio * max : 0
  })
}

function onSourceTextareaInput(ev: Event) {
  const val = (ev.target as HTMLTextAreaElement).value
  rawSource.value = val
  emit('update:modelValue', val)
}

/** 原始碼模式：同樣支援 Ctrl+Z／Cmd+Z 復原（macOS 的 Ctrl+Z 預設不會觸發 textarea 原生復原） */
function onSourceKeydown(ev: KeyboardEvent) {
  const mod = ev.ctrlKey || ev.metaKey
  if (!mod || ev.altKey) return
  const key = ev.key.toLowerCase()
  if (key === 'z') {
    ev.preventDefault()
    try {
      document.execCommand(ev.shiftKey ? 'redo' : 'undo')
    } catch {
      // 不支援 execCommand 的環境退回原生行為
    }
  } else if (key === 'y') {
    ev.preventDefault()
    try {
      document.execCommand('redo')
    } catch {
      // 同上
    }
  }
}

// ── 閱讀位置記憶（存 localStorage，不上傳後端）──────────────────
// 必須宣告在下面切換筆記的 watch 之前：watch 回呼會讀取這些狀態。

/** 捲動停止後多久寫入一次，避免每個 scroll 事件都打 localStorage */
const SCROLL_SAVE_DELAY = 500

const sourceTextareaRef = ref<HTMLTextAreaElement | null>(null)
/** 內文捲動容器：切換筆記時要回到上次的閱讀位置 */
const editorBodyRef = ref<HTMLElement | null>(null)

let scrollSaveTimer: number | null = null
/** 恢復位置期間抑制寫入：否則 setContent 造成的 scrollTop=0 會覆蓋掉記憶 */
let suppressScrollSave = false
/** 每次恢復遞增；用來忽略上一輪遲到的圖片載入校正 */
let restoreSession = 0
/** 上一篇筆記的內容指紋：換篇時要用它把舊位置寫回正確的 key */
let lastNoteEtag = props.scrollEtag

/** 目前真正在捲動的元素：原始碼模式用 textarea，其餘用外層容器 */
function activeScroller(): HTMLElement | null {
  if (mode.value === 'source' && sourceTextareaRef.value) return sourceTextareaRef.value
  return editorBodyRef.value
}

function hasSearchTerms(): boolean {
  return normalizeSearchTerms(props.searchTerms).length > 0
}

/** 立即寫入目前的捲動位置；可指定要寫回哪一篇與哪個內容指紋（切換筆記時寫舊的） */
function flushScrollPosition(keyPath?: string, etag?: string) {
  if (scrollSaveTimer !== null) {
    window.clearTimeout(scrollSaveTimer)
    scrollSaveTimer = null
  }
  if (suppressScrollSave) return
  const el = activeScroller()
  if (!el) return
  const key = scrollMemoryKey(props.scrollScope, keyPath ?? props.noteKey)
  if (!key) return
  saveScrollPosition(
    key,
    el.scrollTop,
    el.scrollHeight - el.clientHeight,
    el.scrollHeight,
    etag ?? props.scrollEtag
  )
}

/** scroll 事件：節流寫入 */
function scheduleScrollSave() {
  closeImageMenu()
  if (suppressScrollSave) return
  if (scrollSaveTimer !== null) return
  scrollSaveTimer = window.setTimeout(() => {
    scrollSaveTimer = null
    flushScrollPosition()
  }, SCROLL_SAVE_DELAY)
}

/**
 * 切換筆記時恢復閱讀位置。
 * - 有搜尋關鍵字時不介入，位置交給高亮定位決定
 * - 沒有記錄（或內容已大改）就回到頂端
 */
function restoreScrollForNote() {
  if (hasSearchTerms()) {
    // 位置交給搜尋高亮決定；務必解除抑制，否則之後的捲動都不會被記住
    suppressScrollSave = false
    return
  }
  const key = scrollMemoryKey(props.scrollScope, props.noteKey)
  if (!key) {
    suppressScrollSave = false
    return
  }

  const session = ++restoreSession
  suppressScrollSave = true

  const apply = () => {
    if (session !== restoreSession) return
    const el = activeScroller()
    if (!el) return
    const target = loadScrollPosition(key, el.scrollHeight - el.clientHeight, el.scrollHeight, props.scrollEtag)
    el.scrollTop = target ?? 0
  }

  apply()
  void nextTick(() => {
    apply()
    requestAnimationFrame(() => {
      if (session !== restoreSession) return
      apply()
      suppressScrollSave = false
    })
  })
}

/** 圖片載入後高度會變，位置需要再校正一次（只認最新一輪恢復） */
function onContentImageLoad() {
  if (suppressScrollSave) return
  const session = restoreSession
  const key = scrollMemoryKey(props.scrollScope, props.noteKey)
  if (!key) return
  window.setTimeout(() => {
    if (session !== restoreSession) return
    const el = activeScroller()
    if (!el || !el.isConnected) return
    // 使用者已經自己捲動過就不要回拉
    if (el.scrollTop > 0) return
    const target = loadScrollPosition(key, el.scrollHeight - el.clientHeight, el.scrollHeight, props.scrollEtag)
    if (target !== null) el.scrollTop = target
  }, 120)
}

watch(
  () => [props.noteKey, props.modelValue] as const,
  ([newKey, newVal], [oldKey]) => {
    // 換到另一篇筆記：先把握舊筆記目前的閱讀位置寫回，再換內容
    if (newKey !== oldKey) {
      flushScrollPosition(oldKey, lastNoteEtag)
      // 內容替換過程會把 scrollTop 歸零，先抑制寫入以免覆蓋記憶
      suppressScrollSave = true
    }
    // 同一篇的 etag 變了（例如存檔後）也要更新，下次切換才寫回正確的指紋
    if (props.scrollEtag !== lastNoteEtag) lastNoteEtag = props.scrollEtag
    // 若是外部載入新筆記或 SSE 外部同步更新，刷新編輯器內容且不觸發假性 dirty
    if (newKey !== oldKey || newVal !== rawSource.value) {
      rawSource.value = newVal
      if (editor.value) {
        isSyncingFromProp = true
        editor.value.commands.setContent(
          rewriteRelativeAssetsToApi(newVal, props.resolveAssetUrl),
          false
        )
        isSyncingFromProp = false
      }
      if (newKey !== oldKey || collectImageSources(newVal).length > 0) {
        window.setTimeout(() => {
          void localizeRemoteImages()
        }, 0)
      }
      // 換到另一篇筆記：嘗試還原上次的閱讀位置（沒有記錄才回頂端）
      if (newKey !== oldKey) restoreScrollForNote()
    }
  }
)

watch(
  () => props.readonly,
  (ro) => {
    editor.value?.setEditable(!ro)
  }
)

// ── 搜尋導覽（符合數量＋上一個／下一個）────────────────────────
/** 原始碼模式的符合清單：依 rawSource 即時計算，編輯時數字會跟著變 */
const sourceSearchRanges = computed(() => sourceMatchRanges(rawSource.value, props.searchTerms))
/** 原始碼模式目前定位的索引（0-based） */
const sourceSearchActive = ref(0)
/** 所見即所得模式的導覽狀態；由 ProseMirror 外掛算出後同步到這裡 */
const richSearchNav = ref<SearchNavState>({ total: 0, current: 0 })
/** 使用者按 × 關閉導覽列；換筆記或關鍵字變動時會重置 */
const searchNavDismissed = ref(false)

const searchNavState = computed<SearchNavState>(() => {
  if (mode.value !== 'source') return richSearchNav.value
  const total = sourceSearchRanges.value.length
  if (total === 0) return { total: 0, current: 0 }
  return { total, current: Math.min(sourceSearchActive.value, total - 1) + 1 }
})

/** 有搜尋關鍵字且未被關閉時顯示導覽列（即使 0 筆也顯示，讓使用者知道這篇沒有符合） */
const showSearchNav = computed(() => hasSearchTerms() && !searchNavDismissed.value)

function refreshRichSearchNav(ed: CoreEditor | null | undefined = editor.value) {
  richSearchNav.value = ed ? getSearchNav(ed) : { total: 0, current: 0 }
}

/** 原始碼模式：定位第一個符合處（切換筆記或關鍵字時呼叫） */
function revealFirstSourceMatch() {
  const el = sourceTextareaRef.value
  const first = sourceSearchRanges.value[0]
  if (el && first) revealSourceMatch(el, rawSource.value, first)
}

/** 上一個（-1）／下一個（+1）符合，會循環 */
function stepSearch(delta: 1 | -1) {
  if (mode.value === 'source') {
    const ranges = sourceSearchRanges.value
    const total = ranges.length
    if (total === 0) return
    const next = (Math.min(sourceSearchActive.value, total - 1) + delta + total) % total
    sourceSearchActive.value = next
    const el = sourceTextareaRef.value
    if (el) revealSourceMatch(el, rawSource.value, ranges[next])
    return
  }
  const ed = editor.value
  if (!ed) return
  richSearchNav.value = stepSearchMatch(ed, delta, editorBodyRef.value)
}

/**
 * 搜尋區塊的鍵盤操作（掛在整個編輯器外殼上，焦點在編輯區或導覽列都有效）：
 * F3／Ctrl+G（macOS 為 ⌘G）下一個，Shift+F3／Shift+Ctrl+G 上一個，Esc 關閉導覽列。
 * 導覽列沒有符合時不攔截按鍵，讓瀏覽器原生行為照常運作。
 */
/**
 * 搜尋高亮時焦點通常還在搜尋框／搜尋面板，符合文字的選取只存在 ProseMirror 裡、
 * 沒有同步到 DOM，Ctrl+C 會複製到搜尋框（或什麼都沒有）。
 * 這裡在文件層攔截 copy：焦點不在編輯區、也沒有其他文字選取時，
 * 改複製編輯器目前選取的符合文字。搜尋框裡有選取文字時不攔截，維持原生複製。
 */
function onDocumentCopy(event: ClipboardEvent) {
  const ed = editor.value
  if (!ed || mode.value !== 'wysiwyg' || !hasSearchTerms()) return
  const { selection } = ed.state
  if (selection.empty) return
  const target = event.target as HTMLElement | null
  if (target && editorBodyRef.value?.contains(target)) return
  if (target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement) {
    if (target.selectionStart !== target.selectionEnd) return
  }
  const domSelection = window.getSelection()
  if (domSelection && !domSelection.isCollapsed && domSelection.toString()) return
  const slice = selection.content()
  event.preventDefault()
  if (tryCopyImages(ed.view, slice)) return
  const { dom, text } = ed.view.serializeForClipboard(slice)
  event.clipboardData?.setData('text/plain', text)
  event.clipboardData?.setData('text/html', styledCopiedHtml(dom))
}

function onEditorShellKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && imageMenu.value) {
    closeImageMenu()
    return
  }
  if (!showSearchNav.value) return
  if (e.key === 'Escape') {
    searchNavDismissed.value = true
    return
  }
  if (searchNavState.value.total === 0) return
  const isF3 = e.key === 'F3'
  const isFindNext = (e.ctrlKey || e.metaKey) && !e.altKey && (e.key === 'g' || e.key === 'G')
  if (isF3 || isFindNext) {
    e.preventDefault()
    stepSearch(e.shiftKey ? -1 : 1)
  }
}

// ── 表格橫向滑動提示 ─────────────────────────────────────────
/**
 * 手機（320–360dp）遇到多欄表格一定得橫向滑，但 `overflow-x: auto` 本身**沒有任何視覺線索**，
 * 使用者只會覺得「右邊的字被切掉了」。這裡量出「有沒有溢出、滑到哪裡」，
 * 用 `data-scroll` 讓 CSS 在還沒看到的那一側打漸層遮罩（ProseMirror 會重建 DOM，
 * 所以每次 transaction 都重算一次）。
 */
let tableHintRaf = 0

function syncTableHints() {
  const root = editorBodyRef.value
  if (!root) return
  root.querySelectorAll<HTMLElement>('.tableWrapper').forEach((wrap) => {
    const overflow = wrap.scrollWidth - wrap.clientWidth
    if (overflow <= 1) {
      if (wrap.hasAttribute('data-scroll')) wrap.removeAttribute('data-scroll')
      return
    }
    const atStart = wrap.scrollLeft <= 1
    const atEnd = wrap.scrollLeft >= overflow - 1
    const next = atStart ? 'start' : atEnd ? 'end' : 'mid'
    if (wrap.dataset.scroll !== next) wrap.dataset.scroll = next
  })
}

function scheduleTableHints() {
  if (tableHintRaf) return
  tableHintRaf = requestAnimationFrame(() => {
    tableHintRaf = 0
    syncTableHints()
  })
}

function onTableScroll(event: Event) {
  const el = event.target as HTMLElement | null
  if (el?.classList?.contains('tableWrapper')) scheduleTableHints()
}

/**
 * 觸控裝置的圖片／附件點擊入口。
 *
 * ProseMirror 的 `handleClick` 只掛在它自己的 mousedown/mouseup 流程上，而它在
 * `mousedown` 開頭就有 `if (input.lastTouch > now - 500) return false`——觸控點完
 * 一定在 500ms 內補送合成的 mousedown，因此**行動端這個 handler 永遠不會被呼叫**。
 * 症狀就是「點一下沒反應，等一下再點才開」。
 *
 * 這裡改聽原生 `click`（觸控一定會送，且不受 lastTouch 影響），與 `handleClick`
 * 共用 `emitOpenAttachment` 去重，桌機也不會變成開兩次。
 */
function onEditorNativeClick(event: MouseEvent) {
  // 複製圖片選單開啟中：吞掉長按放開的 trailing click，不要開燈箱蓋住選單
  if (imageMenu.value) return
  const target = event.target as HTMLElement | null
  if (!target) return
  if (target.tagName === 'IMG') {
    const rel = extractRelFromAttr((target as HTMLImageElement).getAttribute('src') ?? '')
    if (!rel) return
    event.preventDefault()
    emitOpenAttachment(rel)
    return
  }
  const anchor = target.closest('a') as HTMLAnchorElement | null
  if (!anchor) return
  const href = anchor.getAttribute('href') ?? ''
  const rel = extractRelFromAttr(href)
  if (!rel) return
  // 相對路徑附件（attachments/…）：不要讓 WebView 直接導航到檔案網址
  event.preventDefault()
  emitOpenAttachment(rel)
}

// 切換筆記或搜尋關鍵字時重新套用高亮；只在這些來源變動時定位，編輯中不會因內容變動而跳動
watch(
  () => [editor.value, props.noteKey, normalizeSearchTerms(props.searchTerms).join('\n')] as const,
  () => {
    const ed = editor.value
    if (!ed) return
    const terms = normalizeSearchTerms(props.searchTerms)
    // 新的關鍵字或新的筆記：重新顯示導覽列，並從第一處開始
    searchNavDismissed.value = false
    sourceSearchActive.value = 0
    applySearchHighlight(ed, terms, editorBodyRef.value)
    refreshRichSearchNav(ed)
    if (terms.length > 0 && mode.value === 'source') revealFirstSourceMatch()
    // 換筆記／重繪後表格位置歸零，提示也要跟著重算
    void nextTick(() => scheduleTableHints())
  },
  { flush: 'post' }
)

// 切換模式時，兩種模式的目前索引各自獨立：回到第一處並同步計數
watch(mode, () => {
  sourceSearchActive.value = 0
  refreshRichSearchNav()
})

onMounted(() => {
  // 切換語系時，空筆記的 placeholder 是 ProseMirror decoration 算出來的，
  // Vue 重繪不會重算它；送一個空 transaction 讓它重新取文案。
  // 只在內容為空時做（沒有內容可丟，也不會觸發存檔）。
  watch(locale, () => {
    const ed = editor.value
    if (ed && ed.isEmpty) ed.view.dispatch(ed.state.tr)
  })
  // 初次進入（含重新整理）時恢復上一篇的閱讀位置
  void nextTick(() => restoreScrollForNote())
  // 圖片載入完成會改變高度，補校正一次（capture 因為 load 事件不冒泡）
  editorBodyRef.value?.addEventListener('load', onContentImageLoad, true)
  // 表格是否需要「可橫向滑動」的提示（scroll 不冒泡，只能掛 capture）
  editorBodyRef.value?.addEventListener('scroll', onTableScroll, true)
  // 觸控的圖片／附件點擊（capture：不讓 ProseMirror 或原生連結導航先吃掉）
  editorBodyRef.value?.addEventListener('click', onEditorNativeClick, true)
  document.addEventListener('copy', onDocumentCopy)
  void nextTick(() => syncTableHints())
  window.addEventListener('resize', scheduleTableHints)
})

onBeforeUnmount(() => {
  window.clearTimeout(copyToastTimer)
  cancelLongPress()
  editorBodyRef.value?.removeEventListener('load', onContentImageLoad, true)
  editorBodyRef.value?.removeEventListener('scroll', onTableScroll, true)
  editorBodyRef.value?.removeEventListener('click', onEditorNativeClick, true)
  document.removeEventListener('copy', onDocumentCopy)
  window.removeEventListener('resize', scheduleTableHints)
  if (tableHintRaf) cancelAnimationFrame(tableHintRaf)
  // 離開前把目前位置寫回（元件被銷毀時 scroll 事件不會再有機會觸發）
  flushScrollPosition()
  editor.value?.destroy()
})

/** 取目前內容渲染後的 HTML（圖片 src 已是絕對 API URL），供桌面版匯出 PDF 列印使用。 */
function getHtml(): string {
  if (editor.value) return editor.value.getHTML()
  return rawSource.value
}

defineExpose({ getHtml })
</script>

<template>
  <div class="editor-shell bg-white dark:bg-zinc-950" @keydown="onEditorShellKeydown">
    <EditorToolbar
      :editor="editor"
      :mode="mode"
      :uploading="uploading"
      :readonly="readonly"
      :mobile-upload-chooser="mobileUploadChooser"
      @update:mode="handleModeChange"
      @select-files="uploadAndInsertFiles"
    />

    <!--
      搜尋導覽列放在工具列與內容之間的「頂部一列」，而不是浮在內文上：
      · 不遮住內文，也不會蓋掉正在高亮的那一處（手機窄螢幕尤其重要）
      · 行動端底部已有工具列與軟鍵盤，所以不放在底部
      · 位於編輯器外殼內，安全區域已由外層處理，不需另外加 inset
    -->
    <div
      v-if="showSearchNav"
      class="search-nav"
      data-testid="editor-search-nav"
    >
      <span
        class="search-nav__count"
        aria-live="polite"
        data-testid="editor-search-count"
      >
        <template v-if="searchNavState.total > 0">
          {{ t('editor.search.counter', { current: searchNavState.current, total: searchNavState.total }) }}
        </template>
        <template v-else>{{ t('editor.search.none') }}</template>
      </span>
      <button
        type="button"
        class="search-nav__btn"
        data-testid="editor-search-prev"
        :disabled="searchNavState.total === 0"
        :title="t('editor.search.prev')"
        :aria-label="t('editor.search.prev')"
        aria-keyshortcuts="Shift+F3"
        @click="stepSearch(-1)"
      >
        <ChevronUp class="w-4 h-4" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="search-nav__btn"
        data-testid="editor-search-next"
        :disabled="searchNavState.total === 0"
        :title="t('editor.search.next')"
        :aria-label="t('editor.search.next')"
        aria-keyshortcuts="F3"
        @click="stepSearch(1)"
      >
        <ChevronDown class="w-4 h-4" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="search-nav__btn"
        data-testid="editor-search-close"
        :title="t('editor.search.close')"
        :aria-label="t('editor.search.close')"
        aria-keyshortcuts="Escape"
        @click="searchNavDismissed = true"
      >
        <X class="w-4 h-4" aria-hidden="true" />
      </button>
    </div>

    <div ref="editorBodyRef" class="editor-body" @scroll.passive="scheduleScrollSave">
      <EditorContent v-show="mode === 'wysiwyg'" :editor="editor" class="h-full" />

      <div v-if="mode === 'source'" class="h-full max-w-4xl mx-auto px-6 py-5">
        <textarea
          ref="sourceTextareaRef"
          :value="rawSource"
          :readonly="readonly"
          spellcheck="false"
          class="w-full h-full min-h-[65vh] resize-none bg-transparent outline-none font-mono text-sm leading-relaxed text-slate-800 dark:text-zinc-200"
          :placeholder="t('editor.rawPlaceholder')"
          @input="onSourceTextareaInput"
          @keydown="onSourceKeydown"
          @scroll.passive="scheduleScrollSave"
        />
      </div>
    </div>

    <!-- 右鍵圖片選單 -->
    <div
      v-if="imageMenu"
      class="fixed inset-0 z-[60]"
      @click="closeImageMenu"
      @contextmenu.prevent="closeImageMenu"
      @wheel.passive="closeImageMenu"
    ></div>
    <div
      v-if="imageMenu"
      role="menu"
      class="fixed z-[61] min-w-[180px] rounded-lg border border-zinc-200 bg-white py-1 shadow-lg dark:border-zinc-700 dark:bg-zinc-900"
      :style="{ left: `${imageMenu.x}px`, top: `${imageMenu.y}px` }"
    >
      <button
        type="button"
        role="menuitem"
        class="flex w-full items-center gap-2 px-3 py-2 text-left text-sm text-zinc-800 hover:bg-zinc-100 dark:text-zinc-100 dark:hover:bg-zinc-800"
        @click="onImageMenuCopy"
      >
        <Copy class="h-4 w-4" aria-hidden="true" />
        {{ t('editor.copyImage') }}
      </button>
    </div>

    <!-- 複製圖片結果提示 -->
    <div
      v-if="copyToast"
      role="status"
      class="absolute bottom-6 left-1/2 z-[61] -translate-x-1/2 rounded-full px-4 py-2 text-sm text-white shadow-lg"
      :class="copyToast.ok ? 'bg-zinc-900 dark:bg-zinc-100 dark:text-zinc-900' : 'bg-red-600'"
    >
      {{ copyToast.text }}
    </div>
  </div>
</template>

<style>
.editor-shell {
  position: relative;
  height: 100%;
  min-height: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.editor-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow-x: hidden;
  overflow-y: scroll;
}
.webnote-prose {
  font-size: 0.95rem;
  line-height: 1.75;
  color: rgb(30 41 59);
}
.dark .webnote-prose {
  color: rgb(228 228 231);
}
.webnote-prose h1 {
  font-size: 1.65rem;
  font-weight: 700;
  margin: 1.25rem 0 0.65rem;
  line-height: 1.3;
}
.webnote-prose h2 {
  font-size: 1.35rem;
  font-weight: 600;
  margin: 1.15rem 0 0.55rem;
  padding-bottom: 0.25rem;
  border-bottom: 1px solid rgba(148, 163, 184, 0.25);
}
.webnote-prose h3 {
  font-size: 1.12rem;
  font-weight: 600;
  margin: 1rem 0 0.45rem;
}
.webnote-prose p {
  margin: 0.55rem 0;
}
.webnote-prose ul {
  list-style-type: disc;
  padding-inline-start: 1.5rem;
  margin: 0.5rem 0;
}
.webnote-prose ol {
  list-style-type: decimal;
  padding-inline-start: 1.5rem;
  margin: 0.5rem 0;
}
.webnote-prose ul[data-type='taskList'] {
  list-style: none;
  padding-inline-start: 0.25rem;
}
.webnote-prose ul[data-type='taskList'] li {
  display: flex;
  align-items: flex-start;
  gap: 0.5rem;
  margin: 0.3rem 0;
}
.webnote-prose ul[data-type='taskList'] li > label {
  margin-top: 0.25rem;
}
.webnote-prose blockquote {
  border-inline-start: 3px solid rgb(16, 185, 129);
  padding-inline-start: 1rem;
  color: rgb(100 116 139);
  margin: 0.85rem 0;
}
.dark .webnote-prose blockquote {
  color: rgb(161 161 170);
}
.webnote-prose code {
  background-color: rgba(148, 163, 184, 0.18);
  padding: 0.15rem 0.35rem;
  border-radius: 0.25rem;
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 0.86em;
}
.webnote-prose pre {
  background-color: rgb(15 23 42);
  color: rgb(241 245 249);
  padding: 0.95rem 1.1rem;
  border-radius: 0.5rem;
  overflow-x: auto;
  margin: 0.85rem 0;
  font-size: 0.85rem;
  line-height: 1.6;
}
.webnote-prose pre code {
  background: transparent;
  padding: 0;
  color: inherit;
}
.webnote-prose img {
  display: block;
  width: auto;
  max-width: min(100%, 520px);
  max-height: 240px;
  object-fit: contain;
  border-radius: 0.5rem;
  border: 1px solid rgba(148, 163, 184, 0.25);
  margin: 0.75rem 0;
  background: rgba(148, 163, 184, 0.08);
  cursor: zoom-in;
  /* Android WebView 會把長按／拖曳圖片當成「另存圖片」，把點擊吃掉；
     圖片在這裡只是預覽入口，關掉原生拖曳與長按選單。 */
  -webkit-user-drag: none;
  -webkit-touch-callout: none;
  user-select: none;
}
.webnote-prose a {
  color: rgb(5, 150, 105);
  text-decoration: underline;
  text-underline-offset: 2px;
  cursor: pointer;
}
.dark .webnote-prose a {
  color: rgb(52, 211, 153);
}
.webnote-prose table {
  border-collapse: collapse;
  width: 100%;
  margin: 0.85rem 0;
  font-size: 0.9rem;
}
/*
 * 窄螢幕（360dp 以下）多欄表格的 min-content 一定比畫面寬，會把整頁撐出去。
 * 捲動要放在 ProseMirror 自己加的 `.tableWrapper` 上，**不要**對 table 寫
 * `display:block`：那會讓 tr/td 生成匿名 table box，`resizable: true` 的欄寬拖曳
 * （prosemirror-tables 量 table 的 rect）會跟著失準。
 */
.webnote-prose .tableWrapper {
  overflow-x: auto;
  max-width: 100%;
  overscroll-behavior-x: contain;
}
/*
 * 多欄表格在 320–360dp 一定超出畫面，只能橫向滑。純 `overflow-x: auto` 沒有任何線索，
 * 使用者會以為右邊的字被裁掉；依目前捲動位置在「還看不到」的一側打漸層遮罩
 * （data-scroll 由 WebNoteEditor 量測後設定）。遮罩用 mask 而非背景，
 * 才會蓋在表格的框線與文字上。
 */
.webnote-prose .tableWrapper[data-scroll='start'] {
  mask-image: linear-gradient(to inline-end, #000 82%, transparent 100%);
  -webkit-mask-image: linear-gradient(to inline-end, #000 82%, transparent 100%);
}
.webnote-prose .tableWrapper[data-scroll='mid'] {
  mask-image: linear-gradient(to inline-end, transparent 0, #000 14%, #000 86%, transparent 100%);
  -webkit-mask-image: linear-gradient(to inline-end, transparent 0, #000 14%, #000 86%, transparent 100%);
}
.webnote-prose .tableWrapper[data-scroll='end'] {
  mask-image: linear-gradient(to inline-end, transparent 0, #000 18%);
  -webkit-mask-image: linear-gradient(to inline-end, transparent 0, #000 18%);
}
.webnote-prose th,
.webnote-prose td {
  border: 1px solid rgba(148, 163, 184, 0.35);
  padding: 0.45rem 0.65rem;
  text-align: start;
}
.webnote-prose th {
  background-color: rgba(148, 163, 184, 0.12);
  font-weight: 600;
}
.webnote-prose hr {
  border: none;
  border-top: 1px solid rgba(148, 163, 184, 0.3);
  margin: 1.25rem 0;
}
.webnote-prose .webnote-search-hit {
  background-color: rgba(250, 204, 21, 0.5);
  border-radius: 0.2rem;
  box-decoration-break: clone;
  -webkit-box-decoration-break: clone;
}
.dark .webnote-prose .webnote-search-hit {
  background-color: rgba(250, 204, 21, 0.38);
}
/* 目前定位的那一處：比其他符合更醒目（橘色），方便在多處之間辨認 */
.webnote-prose .webnote-search-hit-active {
  background-color: rgba(249, 115, 22, 0.55);
  box-shadow: 0 0 0 1px rgba(234, 88, 12, 0.55);
}
.dark .webnote-prose .webnote-search-hit-active {
  background-color: rgba(249, 115, 22, 0.45);
}

/* ── 搜尋導覽列（頂部一列）──────────────────────────────────── */
.search-nav {
  display: flex;
  align-items: center;
  gap: 0.125rem;
  flex-shrink: 0;
  min-height: 2.25rem;
  padding: 0.125rem 0.5rem;
  border-bottom: 1px solid rgba(148, 163, 184, 0.3);
  background-color: rgba(254, 243, 199, 0.5);
  color: #475569;
  font-size: 0.8125rem;
  line-height: 1.25rem;
}
.dark .search-nav {
  background-color: rgba(120, 53, 15, 0.22);
  border-bottom-color: rgba(63, 63, 70, 0.7);
  color: #d4d4d8;
}
.search-nav__count {
  /* 計數靠左，按鈕靠右（RTL 會自動對調） */
  margin-inline-end: auto;
  padding-inline-start: 0.25rem;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.search-nav__btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 2rem;
  height: 2rem;
  border-radius: 0.375rem;
  color: inherit;
  background: transparent;
  border: none;
  cursor: pointer;
  flex-shrink: 0;
}
.search-nav__btn:hover:not(:disabled) {
  background-color: rgba(15, 23, 42, 0.07);
}
.dark .search-nav__btn:hover:not(:disabled) {
  background-color: rgba(255, 255, 255, 0.08);
}
.search-nav__btn:focus-visible {
  outline: 2px solid #f59e0b;
  outline-offset: 1px;
}
.search-nav__btn:disabled {
  opacity: 0.4;
  cursor: default;
}
/* 手機（<640px）拉高到 44px 觸控目標，與全站 main.css 的規範一致 */
@media (max-width: 639px) {
  .search-nav {
    min-height: 3rem;
    padding-block: 0.25rem;
    gap: 0.25rem;
  }
  .search-nav__btn {
    width: 2.75rem;
    height: 2.75rem;
  }
}
/* 360px 以下（小型 Android）仍要放得下：計數不換行，按鈕維持 44px */
@media (max-width: 359px) {
  .search-nav__count {
    font-size: 0.75rem;
  }
}
.webnote-prose p.is-editor-empty:first-child::before {
  content: attr(data-placeholder);
  float: inline-start;
  color: rgb(148 163 184);
  pointer-events: none;
  height: 0;
}
</style>
