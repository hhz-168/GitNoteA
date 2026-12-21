<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { AttachmentInfo, OfficeEditorResponse } from '@webnote/shared-types'
import { DocumentEditor } from '@onlyoffice/document-editor-vue'
import { NSpin } from 'naive-ui'
import { FileText, X } from 'lucide-vue-next'
import { webnoteApi } from '../api/client'
import { t } from '@/i18n'

const props = withDefaults(
  defineProps<{
    show: boolean
    notePath: string
    attachment: AttachmentInfo | null
    /** 強制唯讀提示（分享閱讀） */
    readonly?: boolean
    /** 自訂取得 config（公開／被分享路徑）；未提供則走擁有者編輯 API */
    configLoader?: (notePath: string, file: string) => Promise<OfficeEditorResponse>
  }>(),
  { readonly: false }
)

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
}>()

const loading = ref(false)
const error = ref('')
const editor = ref<OfficeEditorResponse | null>(null)

// 每次開啟都向後端要一份新的簽章設定（document key 會隨檔案版本改變）
watch(
  () => [props.show, props.attachment?.relPath, props.notePath] as const,
  async ([open]) => {
    editor.value = null
    error.value = ''
    if (!open || !props.attachment) return
    loading.value = true
    try {
      if (props.configLoader) {
        editor.value = await props.configLoader(props.notePath, props.attachment.relPath)
      } else {
        editor.value = await webnoteApi.getOfficeEditorConfig(
          props.notePath,
          props.attachment.relPath,
          props.readonly ? 'view' : 'edit'
        )
      }
    } catch (e) {
      error.value = (e as Error).message
    } finally {
      loading.value = false
    }
  },
  { immediate: true }
)

function close() {
  emit('update:show', false)
}

function onLoadError(code: number, desc: string) {
  error.value = t('office.loadError', { code, desc })
}

/**
 * 錯誤時的退路：把檔案下載下來用本機程式開。
 * （桌面版不會走到這裡——桌面版直接交給系統程式開啟；這裡是 web 部署沒設定
 * ONLYOFFICE 時的唯一出路，總比卡在錯誤訊息好。）
 */
const downloadUrl = computed(() => {
  if (!props.attachment || !props.notePath) return ''
  return webnoteApi.buildAssetUrl(props.notePath, props.attachment.relPath, { download: true })
})
</script>

<template>
  <Teleport to="body">
    <div v-if="show && attachment" class="office-mask" @mousedown.self="close">
      <div class="office-window">
        <div class="office-head">
          <div class="office-title">
            <FileText class="w-4 h-4" />
            <span>{{ attachment.name }}</span>
            <span
              v-if="editor"
              class="office-badge"
              :class="{ 'is-readonly': !editor.canEdit }"
            >
              {{ editor.canEdit ? t('office.editing') : t('office.readOnly') }}
            </span>
          </div>
          <div class="office-actions">
            <span v-if="!readonly && editor?.canEdit" class="office-hint">{{ t('office.autosaveHint') }}</span>
            <span v-else class="office-hint">{{ t('office.readOnlyPreview') }}</span>
            <button type="button" class="icon-only" :title="t('office.close')" @click="close">
              <X class="w-4 h-4" />
            </button>
          </div>
        </div>

        <div class="office-body">
          <div v-if="loading" class="office-state">
            <NSpin />
          </div>
          <div v-else-if="error" class="office-state is-error">
            <span>{{ error }}</span>
            <a v-if="downloadUrl" class="office-fallback" :href="downloadUrl" download>
              {{ t('office.downloadFallback') }}
            </a>
          </div>
          <div v-else-if="editor" class="office-editor-host">
            <DocumentEditor
              id="office-editor"
              :document-server-url="editor.documentServerUrl"
              :config="editor.config as any"
              :on-load-component-error="onLoadError"
            />
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.office-mask {
  position: fixed;
  inset: 0;
  z-index: 4000;
  background: rgba(20, 16, 12, 0.45);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
}
.office-window {
  width: 100%;
  height: 100%;
  display: flex;
  flex-direction: column;
  background: #fff;
  border: 1px solid rgba(63, 58, 52, 0.16);
  border-radius: 12px;
  box-shadow: 0 24px 80px rgba(20, 16, 12, 0.28);
  overflow: hidden;
}
.office-head {
  height: 48px;
  flex: 0 0 48px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 0 8px 0 14px;
  border-bottom: 1px solid rgba(63, 58, 52, 0.1);
  background: #f7f6f3;
}
.office-title {
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 14px;
  font-weight: 650;
  color: #2c2824;
}
.office-title span:nth-child(2) {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.office-badge {
  flex-shrink: 0;
  padding: 2px 8px;
  border-radius: 999px;
  background: #2f6f4e;
  color: #fff;
  font-size: 12px;
  font-weight: 500;
}
.office-badge.is-readonly {
  background: #8a8175;
}
.office-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
}
.office-hint {
  font-size: 12px;
  color: #8a8175;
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
.office-body {
  flex: 1;
  min-height: 0;
  position: relative;
}
.office-editor-host {
  position: absolute;
  inset: 0;
}
.office-editor-host :deep(> div),
.office-editor-host :deep(iframe) {
  width: 100%;
  height: 100%;
}
.office-state {
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  color: #8a8175;
  font-size: 14px;
  padding: 24px;
  text-align: center;
}
.office-state.is-error {
  color: #b3261e;
  flex-direction: column;
  gap: 12px;
}
.office-fallback {
  padding: 6px 14px;
  border-radius: 8px;
  border: 1px solid rgba(63, 58, 52, 0.18);
  background: #fff;
  color: #2c2824;
  font-size: 13px;
  text-decoration: none;
}
</style>
