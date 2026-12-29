<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import type { AttachmentInfo } from '@webnote/shared-types'
import { NSpin } from 'naive-ui'
import { useMediaQuery } from '@vueuse/core'
import {
  Download,
  ExternalLink,
  Copy,
  Check,
  X,
  FileCode,
  FileText,
  ZoomIn,
  ZoomOut
} from 'lucide-vue-next'
import { t } from '@webnote/i18n'

const props = defineProps<{
  show: boolean
  attachment: AttachmentInfo | null
  assetUrl: string
  downloadUrl: string
  rawTextUrl?: string
  /**
   * 是否顯示「新分頁開啟」。
   *
   * 只在瀏覽器裡有意義：附件網址指向殼層的 sidecar（127.0.0.1），系統瀏覽器沒有
   * 登入 cookie，而且殼層的 `open_external` 會封鎖 loopback 網址，按了必定失敗。
   * 桌面／行動殼層因此關掉這個入口，改用「下載」或直接在筆記裡預覽。
   */
  allowExternal?: boolean
  /** 複製圖片本體到剪貼簿（由宿主實作，含文字格式）；回傳是否成功。未提供則不顯示按鈕 */
  onCopyImage?: () => Promise<boolean>
}>()

const canOpenExternal = computed(() => props.allowExternal ?? true)

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
}>()

const codeContent = ref('')
const loadingCode = ref(false)
const copied = ref(false)
const copiedImage = ref(false)

/** 手機燈箱：全螢幕、深色底、單張圖為主角；桌機則維持可拖曳／可縮放的視窗 */
const isMobile = useMediaQuery('(max-width: 640px)')

const width = ref(960)
const height = ref(720)
const left = ref(40)
const top = ref(40)
const resizing = ref(false)

/** 圖片載入狀態：手機網路慢時先給轉圈，失敗時給「下載」而不是一片空白 */
const imageState = ref<'loading' | 'ready' | 'error'>('loading')
const imgEl = ref<HTMLImageElement | null>(null)
const bodyRef = ref<HTMLElement | null>(null)
/** 燈箱根節點：開啟時把焦點移到這裡，收起筆記編輯器的 IME */
const maskRef = ref<HTMLElement | null>(null)

/**
 * 相簿式縮放（Google Photos／系統相簿同款）：
 * - 雙指 pinch 連續倍率（1×～4×）
 * - 雙擊定點切換 1× ↔ 2.5×
 * - 放大後單指拖曳平移，鬆手後夾回可見範圍
 * - 工具列＋／－逐步調整
 * 用 transform（不是改 width／overflow:scroll），才能以 pinch 中心為錨點。
 */
const MIN_SCALE = 1
const MAX_SCALE = 4
const DOUBLE_TAP_SCALE = 2.5
const ZOOM_STEP = 0.5
const scale = ref(1)
const translateX = ref(0)
const translateY = ref(0)
const zoomAnimating = ref(false)
const zoomed = computed(() => scale.value > 1.01)
/** 縮放時短暫顯示倍率（如 250%） */
const showZoomHud = ref(false)
let zoomHudTimer = 0
const zoomPercentLabel = computed(() =>
  t('attach.zoomPercent', { n: Math.round(scale.value * 100) })
)

function flashZoomHud() {
  showZoomHud.value = true
  window.clearTimeout(zoomHudTimer)
  zoomHudTimer = window.setTimeout(() => {
    showZoomHud.value = false
  }, 900)
}

type Edge = 'n' | 's' | 'e' | 'w' | 'ne' | 'nw' | 'se' | 'sw'

function close() {
  emit('update:show', false)
}

function resetZoom(animate = false) {
  zoomAnimating.value = animate
  scale.value = 1
  translateX.value = 0
  translateY.value = 0
  flashZoomHud()
  if (animate) {
    window.setTimeout(() => {
      zoomAnimating.value = false
    }, 220)
  }
}

watch(
  () => props.show,
  (open) => {
    if (open) {
      copiedImage.value = false
      if (!isMobile.value) placeLarge()
      resetImageState()
      prevBodyOverflow = document.body.style.overflow
      document.body.style.overflow = 'hidden'
      document.addEventListener('keydown', onKeydown)
      // 從筆記 contenteditable 點進來時，焦點常還在編輯器 → 行動端 IME 會跟著開。
      // 把焦點移到不可輸入的燈箱根節點，鍵盤就會收起。
      void nextTick(() => {
        const active = document.activeElement
        if (active instanceof HTMLElement && active !== document.body) active.blur()
        maskRef.value?.focus({ preventScroll: true })
      })
    } else {
      document.body.style.overflow = prevBodyOverflow
      document.removeEventListener('keydown', onKeydown)
      resetZoom()
    }
  }
)

// 轉向或把視窗拉寬／縮窄時，兩種版型要各自重新定位
watch(isMobile, (mobile) => {
  resetZoom()
  resetImageState()
  if (props.show && !mobile) placeLarge()
})

watch(
  () => [props.show, props.attachment, props.rawTextUrl] as const,
  async ([isOpen, att, rawUrl]) => {
    codeContent.value = ''
    if (isOpen && att?.kind === 'code' && rawUrl) {
      loadingCode.value = true
      try {
        const resp = await fetch(rawUrl, { credentials: 'include' })
        if (resp.ok) {
          codeContent.value = await resp.text()
        } else {
          codeContent.value = t('attach.loadFailed', { status: resp.status })
        }
      } catch (err) {
        codeContent.value = t('attach.readFailed', { reason: String(err) })
      } finally {
        loadingCode.value = false
      }
    }
  },
  { immediate: true }
)

let prevBodyOverflow = ''

function onKeydown(event: KeyboardEvent) {
  // 燈箱裡 Ctrl+C／Cmd+C 直接複製圖片（有選取文字時維持原生複製）
  if (
    (event.ctrlKey || event.metaKey) &&
    !event.altKey &&
    event.key.toLowerCase() === 'c' &&
    props.attachment?.kind === 'image' &&
    props.onCopyImage &&
    !window.getSelection()?.toString()
  ) {
    event.preventDefault()
    void copyImage()
    return
  }
  if (event.key !== 'Escape') return
  // 放大中先縮回（系統返回也會 dispatch Escape），再關燈箱——跟相簿一致。
  if (scale.value > 1.01) {
    resetZoom(true)
    return
  }
  close()
}

function resetImageState() {
  imageState.value = 'loading'
  resetZoom()
  // 圖片若是快取命中，load 可能在我們掛上監聽前就結束了 → 補一次檢查，
  // 否則會永遠停在轉圈圈（第一次開啟同一張圖最容易遇到）。
  void nextTick(() => {
    const el = imgEl.value
    if (!el) return
    if (el.complete) imageState.value = el.naturalWidth > 0 ? 'ready' : 'error'
  })
}

const imageTransformStyle = computed(() => ({
  transform: `translate3d(${translateX.value}px, ${translateY.value}px, 0) scale(${scale.value})`,
  transition: zoomAnimating.value ? 'transform 0.2s ease-out' : 'none',
  cursor: scale.value > 1 ? 'grab' : 'zoom-in',
  touchAction: 'none',
  willChange: 'transform' as const
}))

function placeLarge() {
  const margin = 28
  width.value = Math.max(720, window.innerWidth - margin * 2)
  height.value = Math.max(520, window.innerHeight - margin * 2)
  left.value = Math.round((window.innerWidth - width.value) / 2)
  top.value = Math.round((window.innerHeight - height.value) / 2)
}

function startResize(edge: Edge, event: PointerEvent) {
  event.preventDefault()
  event.stopPropagation()
  resizing.value = true
  const startX = event.clientX
  const startY = event.clientY
  const start = { w: width.value, h: height.value, l: left.value, t: top.value }

  const onMove = (ev: PointerEvent) => {
    const dx = ev.clientX - startX
    const dy = ev.clientY - startY
    let w = start.w
    let h = start.h
    let l = start.l
    let t = start.t
    if (edge.includes('e')) w = start.w + dx
    if (edge.includes('s')) h = start.h + dy
    if (edge.includes('w')) {
      w = start.w - dx
      l = start.l + dx
    }
    if (edge.includes('n')) {
      h = start.h - dy
      t = start.t + dy
    }

    const minW = 520
    const minH = 360
    const maxW = window.innerWidth - 16
    const maxH = window.innerHeight - 16
    if (w < minW) {
      if (edge.includes('w')) l -= minW - w
      w = minW
    }
    if (h < minH) {
      if (edge.includes('n')) t -= minH - h
      h = minH
    }
    w = Math.min(w, maxW)
    h = Math.min(h, maxH)
    l = Math.min(Math.max(8, l), window.innerWidth - w - 8)
    t = Math.min(Math.max(8, t), window.innerHeight - h - 8)
    width.value = w
    height.value = h
    left.value = l
    top.value = t
  }

  const onUp = () => {
    resizing.value = false
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
  }
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
}

function startMove(event: PointerEvent) {
  if ((event.target as HTMLElement).closest('button, a')) return
  event.preventDefault()
  const startX = event.clientX
  const startY = event.clientY
  const startL = left.value
  const startT = top.value
  const onMove = (ev: PointerEvent) => {
    const maxL = window.innerWidth - width.value - 8
    const maxT = window.innerHeight - height.value - 8
    left.value = Math.min(Math.max(8, startL + ev.clientX - startX), maxL)
    top.value = Math.min(Math.max(8, startT + ev.clientY - startY), maxT)
  }
  const onUp = () => {
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
  }
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
}

async function copyImage() {
  if (!props.onCopyImage) return
  if (await props.onCopyImage()) {
    copiedImage.value = true
    setTimeout(() => {
      copiedImage.value = false
    }, 1800)
  }
}

async function copyCode() {
  if (!codeContent.value) return
  await navigator.clipboard.writeText(codeContent.value)
  copied.value = true
  setTimeout(() => {
    copied.value = false
  }, 1800)
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

// ── 相簿式圖片手勢 ──────────────────────────────────────
const pointers = new Map<number, { x: number; y: number }>()
let gestureMode: 'none' | 'pan' | 'pinch' = 'none'
let panOrigin = { x: 0, y: 0, tx: 0, ty: 0 }
let pinchOrigin = {
  dist: 0,
  scale: 1,
  midX: 0,
  midY: 0,
  tx: 0,
  ty: 0
}
let movedDuringGesture = false
let lastTapAt = 0
let lastTapPos = { x: 0, y: 0 }
/** 手勢結束後短暫忽略 click，避免 pinch／拖曳尾巴誤觸黑底關閉 */
let lastGestureAt = 0

function clamp(n: number, min: number, max: number) {
  return Math.min(max, Math.max(min, n))
}

function pointerDistance(
  a: { x: number; y: number },
  b: { x: number; y: number }
) {
  return Math.hypot(a.x - b.x, a.y - b.y)
}

function pointerMid(
  a: { x: number; y: number },
  b: { x: number; y: number }
) {
  return { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 }
}

/** 依目前倍率把平移夾在「圖片邊緣不離屏太遠」。 */
function clampTranslate(nextScale = scale.value, tx = translateX.value, ty = translateY.value) {
  const body = bodyRef.value
  const img = imgEl.value
  if (!body || !img) return { x: tx, y: ty }
  const bw = body.clientWidth
  const bh = body.clientHeight
  // transform 不影響 layout，clientWidth／Height 就是 1× 時的顯示尺寸
  const baseW = img.clientWidth
  const baseH = img.clientHeight
  if (baseW <= 0 || baseH <= 0) return { x: 0, y: 0 }
  const dispW = baseW * nextScale
  const dispH = baseH * nextScale
  const maxX = Math.max(0, (dispW - bw) / 2)
  const maxY = Math.max(0, (dispH - bh) / 2)
  return {
    x: clamp(tx, -maxX, maxX),
    y: clamp(ty, -maxY, maxY)
  }
}

/**
 * 以螢幕座標為錨點改倍率：保持「手指底下那一點」不動。
 * transform-origin 在圖片中心，所以要反推 translate 補償。
 */
function zoomAt(clientX: number, clientY: number, nextScale: number, animate = false) {
  const body = bodyRef.value
  if (!body) return
  const rect = body.getBoundingClientRect()
  const cx = clientX - rect.left - rect.width / 2
  const cy = clientY - rect.top - rect.height / 2
  const prev = scale.value
  const clamped = clamp(nextScale, MIN_SCALE, MAX_SCALE)
  if (clamped <= MIN_SCALE) {
    resetZoom(animate)
    return
  }
  const ratio = clamped / prev
  const nextTx = cx - (cx - translateX.value) * ratio
  const nextTy = cy - (cy - translateY.value) * ratio
  const clampedPos = clampTranslate(clamped, nextTx, nextTy)
  zoomAnimating.value = animate
  scale.value = clamped
  translateX.value = clampedPos.x
  translateY.value = clampedPos.y
  flashZoomHud()
  if (animate) {
    window.setTimeout(() => {
      zoomAnimating.value = false
    }, 220)
  }
}

function stepZoom(delta: number) {
  const body = bodyRef.value
  if (!body) return
  const rect = body.getBoundingClientRect()
  zoomAt(rect.left + rect.width / 2, rect.top + rect.height / 2, scale.value + delta, true)
}

function toggleZoom(event?: { clientX: number; clientY: number }) {
  lastGestureAt = Date.now()
  const body = bodyRef.value
  if (!body) return
  const rect = body.getBoundingClientRect()
  const x = event?.clientX ?? rect.left + rect.width / 2
  const y = event?.clientY ?? rect.top + rect.height / 2
  if (scale.value > 1.05) {
    resetZoom(true)
  } else {
    zoomAt(x, y, DOUBLE_TAP_SCALE, true)
  }
}

function onImagePointerDown(event: PointerEvent) {
  if (props.attachment?.kind !== 'image' || imageState.value !== 'ready') return
  // 只處理觸控／筆；滑鼠左鍵允許桌面拖曳放大後的圖
  if (event.pointerType === 'mouse' && event.button !== 0) return
  event.preventDefault()
  ;(event.currentTarget as HTMLElement).setPointerCapture?.(event.pointerId)
  pointers.set(event.pointerId, { x: event.clientX, y: event.clientY })
  movedDuringGesture = false
  zoomAnimating.value = false

  if (pointers.size === 2) {
    const pts = [...pointers.values()]
    gestureMode = 'pinch'
    pinchOrigin = {
      dist: Math.max(1, pointerDistance(pts[0], pts[1])),
      scale: scale.value,
      midX: pointerMid(pts[0], pts[1]).x,
      midY: pointerMid(pts[0], pts[1]).y,
      tx: translateX.value,
      ty: translateY.value
    }
  } else if (pointers.size === 1 && scale.value > 1.01) {
    gestureMode = 'pan'
    panOrigin = {
      x: event.clientX,
      y: event.clientY,
      tx: translateX.value,
      ty: translateY.value
    }
  } else {
    gestureMode = 'none'
  }
}

function onImagePointerMove(event: PointerEvent) {
  if (!pointers.has(event.pointerId)) return
  pointers.set(event.pointerId, { x: event.clientX, y: event.clientY })

  if (gestureMode === 'pinch' && pointers.size >= 2) {
    const pts = [...pointers.values()]
    const dist = Math.max(1, pointerDistance(pts[0], pts[1]))
    const mid = pointerMid(pts[0], pts[1])
    const nextScale = clamp(
      pinchOrigin.scale * (dist / pinchOrigin.dist),
      MIN_SCALE,
      MAX_SCALE
    )
    if (Math.abs(dist - pinchOrigin.dist) > 6 || Math.hypot(mid.x - pinchOrigin.midX, mid.y - pinchOrigin.midY) > 4) {
      movedDuringGesture = true
    }
    // 相對 pinch 起點的中點位移，讓雙指平移＋縮放同時成立
    const body = bodyRef.value
    if (!body) return
    const rect = body.getBoundingClientRect()
    const ox = pinchOrigin.midX - rect.left - rect.width / 2
    const oy = pinchOrigin.midY - rect.top - rect.height / 2
    const ratio = nextScale / pinchOrigin.scale
    const baseTx = ox - (ox - pinchOrigin.tx) * ratio
    const baseTy = oy - (oy - pinchOrigin.ty) * ratio
    translateX.value = baseTx + (mid.x - pinchOrigin.midX)
    translateY.value = baseTy + (mid.y - pinchOrigin.midY)
    scale.value = nextScale
    flashZoomHud()
    return
  }

  if (gestureMode === 'pan' && pointers.size === 1) {
    const dx = event.clientX - panOrigin.x
    const dy = event.clientY - panOrigin.y
    if (Math.hypot(dx, dy) > 4) movedDuringGesture = true
    const next = clampTranslate(scale.value, panOrigin.tx + dx, panOrigin.ty + dy)
    translateX.value = next.x
    translateY.value = next.y
  }
}

function onImagePointerUp(event: PointerEvent) {
  if (!pointers.has(event.pointerId)) return
  const pos = pointers.get(event.pointerId)!
  pointers.delete(event.pointerId)

  if (pointers.size < 2 && gestureMode === 'pinch') {
    //  pinch 結束：夾邊界；若縮到接近 1× 就吸附回原尺寸
    lastGestureAt = Date.now()
    if (scale.value <= 1.05) {
      resetZoom(true)
    } else {
      const c = clampTranslate()
      translateX.value = c.x
      translateY.value = c.y
    }
    gestureMode = pointers.size === 1 && scale.value > 1.01 ? 'pan' : 'none'
    if (gestureMode === 'pan') {
      const remain = [...pointers.values()][0]
      panOrigin = {
        x: remain.x,
        y: remain.y,
        tx: translateX.value,
        ty: translateY.value
      }
    }
    lastTapAt = 0
    return
  }

  if (gestureMode === 'pan' && movedDuringGesture) {
    // 真的拖過：夾邊界，不算點擊
    lastGestureAt = Date.now()
    const c = clampTranslate()
    translateX.value = c.x
    translateY.value = c.y
    if (pointers.size === 0) gestureMode = 'none'
    lastTapAt = 0
    return
  }

  // 單指輕點／雙擊（含「已放大時的原地點兩下」——那時 gestureMode 會是 pan，
  // 但不能因為進了 pan 就吞掉雙擊，否則只能放大不能復原）。
  // WebView 的 dblclick 不可靠，用間隔＋位移判斷。
  if (pointers.size === 0 && !movedDuringGesture) {
    const now = Date.now()
    const near =
      Math.abs(pos.x - lastTapPos.x) < 32 && Math.abs(pos.y - lastTapPos.y) < 32
    if (now - lastTapAt < 320 && near) {
      lastTapAt = 0
      gestureMode = 'none'
      /*
       * toggleZoom 吃的是 clientX／clientY；pointers 存的是 { x, y }。
       * 直接把 pos 傳進去會讓 event.clientX 是 undefined，雙擊放大會退回
       * 以「畫面中心」為錨點——在圖片邊緣點兩下時，放大位置跟手指位置不一樣。
       */
      toggleZoom({ clientX: pos.x, clientY: pos.y })
      return
    }
    lastTapAt = now
    lastTapPos = { x: pos.x, y: pos.y }
  }
  if (pointers.size === 0) gestureMode = 'none'
}

function onImagePointerCancel(event: PointerEvent) {
  pointers.delete(event.pointerId)
  if (pointers.size === 0) {
    gestureMode = 'none'
    if (scale.value <= 1.05) resetZoom(true)
    else {
      const c = clampTranslate()
      translateX.value = c.x
      translateY.value = c.y
    }
  }
}

/** 點到圖片外的黑底＝關閉（放大時先縮回，跟相簿一致） */
function onBackdropTap() {
  if (Date.now() - lastGestureAt < 400) return
  if (scale.value > 1.01) {
    resetZoom(true)
    return
  }
  if (isMobile.value) close()
}

/** 桌面滾輪縮放（錨在游標位置） */
function onBodyWheel(event: WheelEvent) {
  if (props.attachment?.kind !== 'image' || imageState.value !== 'ready') return
  event.preventDefault()
  const delta = event.deltaY > 0 ? -0.25 : 0.25
  zoomAt(event.clientX, event.clientY, scale.value + delta)
}

const edges: Edge[] = ['n', 's', 'e', 'w', 'ne', 'nw', 'se', 'sw']

onBeforeUnmount(() => {
  document.body.style.overflow = prevBodyOverflow
  document.removeEventListener('keydown', onKeydown)
  window.clearTimeout(zoomHudTimer)
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="show && attachment"
      ref="maskRef"
      class="preview-mask"
      :class="{ 'is-mobile': isMobile }"
      tabindex="-1"
      role="dialog"
      aria-modal="true"
      @mousedown.self="close"
    >
      <div
        class="preview-window"
        :class="{ 'is-resizing': resizing, 'is-mobile': isMobile }"
        :style="
          isMobile
            ? undefined
            : { width: width + 'px', height: height + 'px', left: left + 'px', top: top + 'px' }
        "
      >
        <div class="preview-head" @pointerdown="isMobile ? undefined : startMove">
          <div class="preview-title">
            <FileCode v-if="attachment.kind === 'code'" class="w-4 h-4 text-emerald-500 shrink-0" />
            <FileText v-else class="w-4 h-4 text-emerald-500 shrink-0" />
            <span class="preview-name">{{ attachment.name }}</span>
            <span class="preview-size">({{ formatBytes(attachment.size) }})</span>
          </div>
          <div class="preview-actions">
            <button
              v-if="attachment.kind === 'image'"
              type="button"
              class="icon-only"
              :title="t('attach.zoomOut')"
              :aria-label="t('attach.zoomOut')"
              :disabled="scale <= MIN_SCALE"
              @click="stepZoom(-ZOOM_STEP)"
            >
              <ZoomOut class="w-4 h-4" />
            </button>
            <button
              v-if="attachment.kind === 'image'"
              type="button"
              class="icon-only"
              :title="t('attach.zoomIn')"
              :aria-label="t('attach.zoomIn')"
              :disabled="scale >= MAX_SCALE"
              @click="stepZoom(ZOOM_STEP)"
            >
              <ZoomIn class="w-4 h-4" />
            </button>
            <button
              v-if="attachment.kind === 'image' && onCopyImage"
              type="button"
              :aria-label="copiedImage ? t('editor.imageCopied') : t('editor.copyImage')"
              @click="copyImage"
            >
              <Check v-if="copiedImage" class="w-3.5 h-3.5 text-emerald-500" />
              <Copy v-else class="w-3.5 h-3.5" />
              <span class="preview-label">{{ copiedImage ? t('editor.imageCopied') : t('editor.copyImage') }}</span>
            </button>
            <button
              v-if="attachment.kind === 'code'"
              type="button"
              :aria-label="copied ? t('attach.copiedCode') : t('attach.copyCode')"
              @click="copyCode"
            >
              <Check v-if="copied" class="w-3.5 h-3.5 text-emerald-500" />
              <Copy v-else class="w-3.5 h-3.5" />
              <span class="preview-label">{{ copied ? t('attach.copiedCode') : t('attach.copyCode') }}</span>
            </button>
            <a
              v-if="canOpenExternal"
              :href="assetUrl"
              target="_blank"
              rel="noopener"
              :aria-label="t('attach.openNewTab')"
            >
              <ExternalLink class="w-3.5 h-3.5" />
              <span class="preview-label">{{ t('attach.openNewTab') }}</span>
            </a>
            <a :href="downloadUrl" class="is-primary" :aria-label="t('attach.downloadNamed', { name: attachment.name })">
              <Download class="w-3.5 h-3.5" />
              <span class="preview-label">{{ t('attach.download') }}</span>
            </a>
            <button type="button" class="icon-only is-close" :title="t('common.close')" :aria-label="t('common.close')" @click="close">
              <X class="w-4 h-4" />
            </button>
          </div>
        </div>

        <div
          ref="bodyRef"
          class="preview-body"
          :class="{ 'is-zoomed': zoomed }"
          :data-android-back-layer="zoomed ? 'image-zoom' : undefined"
          @click.self="onBackdropTap"
          @wheel.prevent="onBodyWheel"
        >
          <div
            v-if="attachment.kind === 'image' && showZoomHud"
            class="zoom-hud"
            aria-live="polite"
          >
            {{ zoomPercentLabel }}
          </div>
          <template v-if="attachment.kind === 'image'">
            <NSpin v-if="imageState === 'loading'" class="preview-spin" />
            <div v-else-if="imageState === 'error'" class="preview-error">
              <p>{{ t('attach.imageFailed') }}</p>
              <a :href="downloadUrl" class="preview-error__download">
                <Download class="w-4 h-4" />
                <span>{{ t('attach.downloadNamed', { name: attachment.name }) }}</span>
              </a>
            </div>
            <img
              ref="imgEl"
              :src="assetUrl"
              :crossorigin="assetUrl.includes('/assets?') ? 'anonymous' : undefined"
              :alt="attachment.name"
              draggable="false"
              :style="
                imageState === 'ready'
                  ? imageTransformStyle
                  : { display: 'none' }
              "
              @load="imageState = 'ready'"
              @error="imageState = 'error'"
              @pointerdown="onImagePointerDown"
              @pointermove="onImagePointerMove"
              @pointerup="onImagePointerUp"
              @pointercancel="onImagePointerCancel"
            />
          </template>
          <iframe
            v-else-if="attachment.kind === 'pdf'"
            :src="assetUrl"
            :title="attachment.name"
          />
          <div v-else-if="attachment.kind === 'code'" class="code-view">
            <div v-if="loadingCode" class="code-loading">
              <NSpin />
            </div>
            <pre v-else><code>{{ codeContent }}</code></pre>
          </div>
          <div v-else class="other-file">
            <p>{{ t('attach.previewUnsupported') }}</p>
            <a :href="downloadUrl" class="is-primary">
              <Download class="w-4 h-4" />
              <span>{{ t('attach.downloadNamed', { name: attachment.name }) }}</span>
            </a>
          </div>
        </div>

        <div
          v-for="edge in isMobile ? [] : edges"
          :key="edge"
          class="resize-edge"
          :class="`edge-${edge}`"
          @pointerdown="startResize(edge, $event)"
        />
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.preview-mask {
  position: fixed;
  inset: 0;
  z-index: 4000;
  background: rgba(20, 16, 12, 0.45);
}
.preview-window {
  position: fixed;
  display: flex;
  flex-direction: column;
  min-width: 520px;
  min-height: 360px;
  background: var(--ws-detail, #fff);
  color: var(--ws-text, #3f3a34);
  border: 1px solid rgba(63, 58, 52, 0.16);
  border-radius: 12px;
  box-shadow: 0 24px 80px rgba(20, 16, 12, 0.28);
  overflow: hidden;
}
.preview-window.is-resizing iframe {
  pointer-events: none;
}
.preview-head {
  height: 48px;
  flex: 0 0 48px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 0 8px 0 14px;
  border-bottom: 1px solid rgba(63, 58, 52, 0.1);
  background: var(--ws-header, #f7f6f3);
  cursor: move;
  user-select: none;
}
.preview-title {
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 14px;
  font-weight: 650;
  color: var(--ws-title, #2c2824);
}
.preview-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.preview-size {
  flex-shrink: 0;
  font-size: 12px;
  font-weight: 500;
  color: var(--ws-muted, #8a8175);
}
.preview-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.preview-actions a,
.preview-actions button {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 30px;
  padding: 0 8px;
  border: 0;
  border-radius: 8px;
  background: var(--ws-input, #fff);
  color: var(--ws-text, #3f3a34);
  font-size: 12px;
  text-decoration: none;
  cursor: pointer;
}
.preview-actions .is-primary {
  background: #2f6f4e;
  color: #fff;
}
.preview-actions .icon-only {
  width: 30px;
  padding: 0;
  justify-content: center;
  background: transparent;
}
.preview-actions .icon-only:disabled {
  opacity: 0.35;
  cursor: default;
}
.preview-body {
  position: relative;
  flex: 1 1 auto;
  min-height: 0;
  background: var(--ws-list, #eceae4);
  color: var(--ws-text, #3f3a34);
  display: flex;
  overflow: hidden;
  touch-action: none;
}
.preview-body img {
  max-width: 100%;
  max-height: 100%;
  margin: auto;
  object-fit: contain;
  user-select: none;
  -webkit-user-drag: none;
}
.preview-spin {
  margin: auto;
}
.preview-error {
  margin: auto;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  padding: 24px;
  color: var(--ws-muted, #6b645b);
  font-size: 13px;
  text-align: center;
}
.preview-error__download {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 8px 14px;
  border-radius: 10px;
  background: #2f6f4e;
  color: #fff;
  text-decoration: none;
  font-weight: 600;
}
.preview-body iframe {
  width: 100%;
  height: 100%;
  border: 0;
  background: var(--ws-detail, #fff);
}
.code-view,
.other-file {
  width: 100%;
  height: 100%;
  overflow: auto;
  background: var(--ws-detail, #fff);
  color: var(--ws-text, #3f3a34);
}
.code-view pre {
  margin: 0;
  padding: 16px;
  font-size: 12px;
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
  color: inherit;
}
.code-view code {
  color: inherit;
}
.code-loading,
.other-file {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
}
.resize-edge {
  position: absolute;
  z-index: 2;
}
.edge-n,
.edge-s {
  left: 12px;
  right: 12px;
  height: 8px;
  cursor: ns-resize;
}
.edge-n { top: 0; }
.edge-s { bottom: 0; }
.edge-e,
.edge-w {
  top: 12px;
  bottom: 12px;
  width: 8px;
  cursor: ew-resize;
}
.edge-e { right: 0; }
.edge-w { left: 0; }
.edge-ne,
.edge-nw,
.edge-se,
.edge-sw {
  width: 14px;
  height: 14px;
}
.edge-se { right: 0; bottom: 0; cursor: nwse-resize; }
.edge-sw { left: 0; bottom: 0; cursor: nesw-resize; }
.edge-ne { right: 0; top: 0; cursor: nesw-resize; }
.edge-nw { left: 0; top: 0; cursor: nwse-resize; }
.edge-se::after {
  content: '';
  position: absolute;
  right: 3px;
  bottom: 3px;
  width: 8px;
  height: 8px;
  border-inline-end: 2px solid #8a8175;
  border-bottom: 2px solid #8a8175;
}
/*
 * 整段包進 :global(...)：:global(.dark) .foo 會被 scoped 編譯吃掉後代，
 * 深色底套上但字色仍是淺色規則 → 浮窗裡「看不到字」。
 * 正文／標題已改走 --ws-*；這裡只補邊框與按鈕底。
 */
:global(.dark .preview-window) {
  border-color: rgba(255, 255, 255, 0.08);
}
:global(.dark .preview-head) {
  border-bottom-color: rgba(255, 255, 255, 0.08);
}
:global(.dark .preview-actions a),
:global(.dark .preview-actions button) {
  background: var(--ws-input, #262420);
}
:global(.dark .preview-actions .icon-only) {
  background: transparent;
}
:global(.dark .preview-actions .is-primary) {
  background: #2f6f4e;
  color: #fff;
}

/*
 * 手機版：整個視窗鋪滿螢幕，永遠深色底。
 *
 * 為什麼不是把桌機的浮動視窗縮小：320–411px 的寬度下，標題列＋四顆按鈕＋邊框
 * 會把圖片擠成一小塊；而且浮動視窗的拖曳／縮放把手在觸控上根本按不準。
 * 圖片類附件的主角是影像本身，chrome（標題、按鈕）應該退到黑底上。
 */
.preview-mask.is-mobile {
  background: #000;
}
.preview-window.is-mobile {
  position: fixed;
  inset: 0;
  width: auto;
  height: auto;
  min-width: 0;
  min-height: 0;
  border: 0;
  border-radius: 0;
  box-shadow: none;
  background: #0b0b0c;
  /* Android WebView 的 env(safe-area) 不含狀態列；改吃殼層注入的 --app-inset-*。
   * 左右維持物理 left／right（裝置瀏海不隨 dir=rtl 翻轉）。 */
  padding-top: var(--app-inset-top, 0px);
  padding-bottom: var(--app-inset-bottom, 0px);
  padding-left: var(--app-inset-left, 0px);
  padding-right: var(--app-inset-right, 0px);
}
.preview-window.is-mobile .preview-head {
  height: 56px;
  flex: 0 0 56px;
  gap: 8px;
  padding: 0 4px 0 14px;
  padding-inline-end: 4px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
  background: #141416;
  cursor: default;
}
.zoom-hud {
  position: absolute;
  top: 50%;
  left: 50%;
  z-index: 5;
  transform: translate(-50%, -50%);
  pointer-events: none;
  padding: 8px 14px;
  border-radius: 999px;
  background: rgba(0, 0, 0, 0.55);
  color: #f5f5f4;
  font-size: 13px;
  font-weight: 600;
  letter-spacing: 0.02em;
}
.preview-window.is-mobile .preview-title {
  gap: 6px;
  font-size: 13px;
  color: #f5f5f4;
}
.preview-window.is-mobile .preview-size {
  color: #a8a29e;
}
.preview-window.is-mobile .preview-actions {
  gap: 2px;
}
.preview-window.is-mobile .preview-actions a,
.preview-window.is-mobile .preview-actions button {
  min-width: 44px;
  height: 44px;
  justify-content: center;
  padding: 0 8px;
  border-radius: 10px;
  background: transparent;
  color: #e7e5e4;
}
.preview-window.is-mobile .preview-actions a:active,
.preview-window.is-mobile .preview-actions button:active {
  background: rgba(255, 255, 255, 0.12);
}
.preview-window.is-mobile .preview-actions .is-primary {
  background: rgb(5, 150, 105);
  color: #fff;
}
.preview-window.is-mobile .preview-actions .is-primary:active {
  background: rgb(4, 120, 87);
}
.preview-window.is-mobile .preview-actions .is-close {
  color: #d6d3d1;
}
.preview-window.is-mobile .preview-label {
  display: none;
}
.preview-window.is-mobile .preview-body {
  background: #0b0b0c;
  overscroll-behavior: none;
  touch-action: none;
}
.preview-window.is-mobile .preview-body img {
  max-width: 100%;
  max-height: 100%;
}
.preview-window.is-mobile .code-view,
.preview-window.is-mobile .other-file {
  background: #0b0b0c;
  color: #e7e5e4;
}
.preview-window.is-mobile .code-view pre {
  padding: 14px;
  font-size: 12px;
}
.preview-window.is-mobile .preview-error {
  color: #d6d3d1;
}
</style>
