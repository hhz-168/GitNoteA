<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { AttachmentInfo, OfficeOpenerInfo } from '@webnote/shared-types'
import { NSpin } from 'naive-ui'
import { FileText, X } from 'lucide-vue-next'
import { webnoteApi } from '../api/client'
import { isNative } from '../platform'
import { t } from '@/i18n'

/**
 * 桌面版：用本機已安裝的程式開啟 Office 附件。
 *
 * 為什麼不用 ONLYOFFICE：Document Server 是一整套要 Docker 的服務，
 * 而使用者電腦上多半已有 Word／WPS／LibreOffice／ONLYOFFICE 桌面版，
 * 直接交給系統開啟既零安裝、也能完整編輯（存回同一個檔案）。
 *
 * 第一個選項固定是「系統預設程式」，由作業系統的檔案關聯決定，
 * 因此裝了什麼就用什麼；其餘是偵測到的程式，讓使用者可以指定偏好。
 */

const props = withDefaults(
  defineProps<{
    show: boolean
    notePath: string
    attachment: AttachmentInfo | null
  }>(),
  {}
)

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
}>()

/** 記住使用者偏好的儲存鍵（依副檔名分開，.pptx 與 .xlsx 可各自不同）。 */
const PREF_PREFIX = 'webnote.officeOpener.'

const loading = ref(false)
const error = ref('')
const openers = ref<OfficeOpenerInfo[]>([])
const selected = ref('default')
const remember = ref(true)
const opening = ref(false)

const ext = computed(() => {
  const name = props.attachment?.name ?? ''
  const dot = name.lastIndexOf('.')
  return dot >= 0 ? name.slice(dot + 1).toLowerCase() : ''
})

const native = computed(() => isNative())

/** 只有一個選項（系統預設）時就不必讓使用者選，直接開。 */
const onlyDefault = computed(() => openers.value.length <= 1)

function prefKey(): string {
  return `${PREF_PREFIX}${ext.value}`
}

function savedPreference(): string {
  try {
    return window.localStorage.getItem(prefKey()) ?? ''
  } catch {
    return ''
  }
}

function storePreference(id: string): void {
  try {
    if (remember.value) window.localStorage.setItem(prefKey(), id)
    else window.localStorage.removeItem(prefKey())
  } catch {
    // localStorage 不可用（隱私模式）不影響開啟
  }
}

async function loadOpeners(): Promise<void> {
  openers.value = []
  error.value = ''
  selected.value = 'default'
  if (!native.value) {
    error.value = t('office.nativeOnly')
    return
  }
  loading.value = true
  try {
    const res = await webnoteApi.listOfficeOpeners(props.attachment?.relPath ?? '')
    openers.value = res.openers
    const saved = savedPreference()
    if (saved && res.openers.some((o) => o.id === saved)) {
      selected.value = saved
    } else {
      // 系統沒有預設關聯時（例如從未設定過），預設選第一個實際程式，
      // 免得使用者按了「開啟」卻只跳出 Windows 的「挑選應用程式」視窗。
      const def = res.openers.find((o) => o.id === 'default')
      const firstApp = res.openers.find((o) => o.kind !== 'default')
      if (def?.hint && firstApp) selected.value = firstApp.id
    }
  } catch (e) {
    error.value = e instanceof Error ? e.message : t('office.loadFailed')
  } finally {
    loading.value = false
  }
}

/** 直接開啟（不經確認）；供只有預設選項或已記住偏好時使用。 */
async function openWith(openerId: string, opts: { quiet?: boolean } = {}): Promise<boolean> {
  if (!props.attachment || !props.notePath) return false
  opening.value = true
  error.value = ''
  try {
    await webnoteApi.openOfficeFile(props.notePath, props.attachment.relPath, openerId)
    if (!opts.quiet) emit('update:show', false)
    return true
  } catch (e) {
    error.value = e instanceof Error ? e.message : t('office.openFailed')
    return false
  } finally {
    opening.value = false
  }
}

async function confirmOpen(): Promise<void> {
  const ok = await openWith(selected.value)
  if (ok) storePreference(selected.value)
}

function close(): void {
  emit('update:show', false)
}

watch(
  () => [props.show, props.attachment?.relPath, props.notePath] as const,
  async ([open]) => {
    if (!open || !props.attachment) return
    await loadOpeners()
    // 已有偏好（或只有系統預設）就直接開，不必每次多按一下。
    const saved = savedPreference()
    if (onlyDefault.value) {
      await openWith('default')
      return
    }
    if (saved && openers.value.some((o) => o.id === saved)) {
      await openWith(saved)
    }
  },
  { immediate: true }
)

function kindLabel(kind: OfficeOpenerInfo['kind']): string {
  if (kind === 'browser') return t('office.kind.browser')
  if (kind === 'app') return t('office.kind.app')
  if (kind === 'chooser') return t('office.kind.chooser')
  return t('office.kind.system')
}

/** 選到系統「開啟方式」時，按鈕要說清楚它只是負責叫出對話框。 */
const confirmLabel = computed(() => {
  if (opening.value) return t('office.opening')
  if (selected.value === 'system-chooser') return t('office.chooseProgram')
  return t('office.open')
})
</script>

<template>
  <Teleport to="body">
    <div v-if="show && attachment" class="opener-mask" @mousedown.self="close">
      <div class="opener-dialog" role="dialog" aria-modal="true">
        <header class="opener-head">
          <div class="opener-title">
            <FileText class="w-4 h-4 shrink-0" />
            <span class="truncate">{{ attachment.name }}</span>
          </div>
          <button type="button" class="icon-only" :title="t('common.close')" :aria-label="t('common.close')" @click="close">
            <X class="w-4 h-4" />
          </button>
        </header>

        <div class="opener-body">
          <p class="opener-lead">{{ t('office.lead') }}</p>

          <div v-if="loading" class="opener-state">
            <NSpin :size="18" />
            <span>{{ t('office.detecting') }}</span>
          </div>

          <div v-else-if="error" class="opener-state is-error">{{ error }}</div>

          <ul v-else class="opener-list">
            <li v-for="o in openers" :key="o.id">
              <label class="opener-item" :class="{ 'is-active': selected === o.id }">
                <input v-model="selected" type="radio" :value="o.id" class="sr-only" />
                <span class="opener-radio" aria-hidden="true" />
                <span class="opener-meta">
                  <span class="opener-name">{{ o.name }}</span>
                  <span class="opener-kind">{{ kindLabel(o.kind) }}</span>
                </span>
              </label>
              <p v-if="selected === o.id && o.hint" class="opener-item-hint">{{ o.hint }}</p>
            </li>
          </ul>

          <p v-if="!loading && !error && onlyDefault" class="opener-tip">
            {{ t('office.onlyDefaultTip') }}
          </p>

          <label v-if="openers.length > 1" class="opener-remember">
            <input v-model="remember" type="checkbox" />
            <span>{{ t('office.remember') }}</span>
          </label>
        </div>

        <footer class="opener-foot">
          <button type="button" class="btn btn-ghost" :disabled="opening" @click="close">{{ t('common.cancel') }}</button>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="loading || opening || !openers.length"
            @click="confirmOpen"
          >
            {{ confirmLabel }}
          </button>
        </footer>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.opener-mask {
  position: fixed;
  inset: 0;
  z-index: 4000;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: rgba(20, 16, 12, 0.45);
}
.opener-dialog {
  width: min(440px, 100%);
  max-height: min(80vh, 620px);
  display: flex;
  flex-direction: column;
  border-radius: 12px;
  border: 1px solid rgba(63, 58, 52, 0.16);
  background: #fff;
  box-shadow: 0 24px 80px rgba(20, 16, 12, 0.28);
  overflow: hidden;
}
.opener-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 8px 10px 14px;
  border-bottom: 1px solid rgba(63, 58, 52, 0.1);
  background: #f7f6f3;
}
.opener-title {
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 14px;
  font-weight: 650;
  color: #2c2824;
}
.opener-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.opener-lead {
  margin: 0;
  font-size: 12px;
  line-height: 1.7;
  color: #8a8175;
}
.opener-state {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 18px 4px;
  font-size: 13px;
  color: #8a8175;
}
.opener-state.is-error {
  color: #b3261e;
}
.opener-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.opener-item {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid rgba(63, 58, 52, 0.12);
  cursor: pointer;
}
.opener-item.is-active {
  border-color: #2f6f4e;
  background: rgba(47, 111, 78, 0.06);
}
.opener-item-hint {
  margin: 2px 0 4px 24px;
  font-size: 11px;
  line-height: 1.6;
  color: #b45309;
}
.opener-radio {
  width: 14px;
  height: 14px;
  flex-shrink: 0;
  border-radius: 50%;
  border: 1.5px solid #b8b0a4;
  transition: box-shadow 0.15s;
}
.opener-item.is-active .opener-radio {
  border-color: #2f6f4e;
  box-shadow: inset 0 0 0 3px #2f6f4e;
}
.opener-meta {
  min-width: 0;
  display: flex;
  align-items: baseline;
  gap: 8px;
}
.opener-name {
  font-size: 13px;
  color: #2c2824;
}
.opener-kind {
  font-size: 11px;
  color: #a89e90;
}
.opener-tip {
  margin: 0;
  font-size: 11px;
  line-height: 1.7;
  color: #a89e90;
}
.opener-remember {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: #8a8175;
  cursor: pointer;
}
.opener-foot {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding: 10px 14px;
  border-top: 1px solid rgba(63, 58, 52, 0.1);
  background: #faf9f7;
}
.icon-only {
  width: 30px;
  height: 30px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 0;
  border-radius: 8px;
  background: #fff;
  color: #3f3a34;
  cursor: pointer;
}
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}
</style>
