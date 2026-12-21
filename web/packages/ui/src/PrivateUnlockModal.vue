<script setup lang="ts">
import { ref, watch, nextTick } from 'vue'
import { Lock, ShieldAlert, KeyRound, AlertTriangle } from 'lucide-vue-next'
import { t } from '@webnote/i18n'

const props = defineProps<{
  show: boolean
  loading?: boolean
  errorMessage?: string
  setupMode?: boolean
  warningText?: string
}>()

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
  (e: 'submit', pin: string): void
  (e: 'setup', pin: string): void
}>()

const pin = ref('')
const confirmPin = ref('')
const localError = ref('')
const pinInputRef = ref<HTMLInputElement | null>(null)

watch(
  () => props.show,
  async (open) => {
    if (!open) return
    pin.value = ''
    confirmPin.value = ''
    localError.value = ''
    const active = document.activeElement
    if (active instanceof HTMLElement) active.blur()
    await nextTick()
    window.setTimeout(() => pinInputRef.value?.focus(), 30)
  }
)

function handleSubmit() {
  if (props.loading) return
  localError.value = ''
  const trimmed = pin.value.trim()
  if (!trimmed) return

  if (props.setupMode) {
    if (trimmed.length < 4) {
      localError.value = t('unlock.pinTooShort')
      return
    }
    if (trimmed !== confirmPin.value.trim()) {
      localError.value = t('unlock.pinMismatch')
      return
    }
    emit('setup', trimmed)
    return
  }

  emit('submit', trimmed)
}

function onKeydown(event: KeyboardEvent) {
  event.stopPropagation()
  if (event.key === 'Escape') {
    event.preventDefault()
    emit('update:show', false)
  }
}
</script>

<template>
  <Teleport to="body">
    <div v-if="show" class="unlock-mask" @mousedown.self="emit('update:show', false)" @keydown="onKeydown">
      <form class="unlock-dialog" @submit.prevent="handleSubmit">
        <div class="unlock-title">
          <div class="unlock-icon">
            <KeyRound v-if="setupMode" class="w-5 h-5" />
            <Lock v-else class="w-5 h-5" />
          </div>
          <div>
            <h3>{{ setupMode ? t('unlock.setupTitle') : t('unlock.unlockTitle') }}</h3>
            <p>
              {{
                setupMode
                  ? t('unlock.setupDesc')
                  : t('unlock.unlockDesc')
              }}
            </p>
          </div>
        </div>

        <div v-if="warningText" class="unlock-warning">
          <AlertTriangle class="w-4 h-4 shrink-0" />
          <span>{{ warningText }}</span>
        </div>

        <div v-if="localError || errorMessage" class="unlock-error">
          <ShieldAlert class="w-4 h-4 shrink-0" />
          <span>{{ localError || errorMessage }}</span>
        </div>

        <input
          ref="pinInputRef"
          v-model="pin"
          type="password"
          autocomplete="off"
          :placeholder="setupMode ? t('unlock.setupPlaceholder') : t('unlock.placeholder')"
          @keydown.stop
        />

        <input
          v-if="setupMode"
          v-model="confirmPin"
          type="password"
          autocomplete="off"
          :placeholder="t('unlock.confirmPlaceholder')"
          @keydown.stop
        />

        <div class="unlock-actions">
          <button type="button" class="btn btn-ghost" @click="emit('update:show', false)">{{ t('common.cancel') }}</button>
          <button
            type="submit"
            class="btn btn-primary"
            :disabled="loading || !pin.trim() || (setupMode && !confirmPin.trim())"
          >
            {{ loading ? t('unlock.working') : setupMode ? t('unlock.setupSubmit') : t('unlock.unlockSubmit') }}
          </button>
        </div>
      </form>
    </div>
  </Teleport>
</template>

<style scoped>
.unlock-mask {
  position: fixed;
  inset: 0;
  z-index: 5000;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(20, 16, 12, 0.45);
}
.unlock-dialog {
  width: min(420px, calc(100vw - 32px));
  padding: 20px;
  border-radius: 14px;
  background: #fff;
  border: 1px solid rgba(63, 58, 52, 0.12);
  box-shadow: 0 24px 70px rgba(20, 16, 12, 0.28);
}
.unlock-title {
  display: flex;
  gap: 12px;
  align-items: center;
}
.unlock-icon {
  width: 36px;
  height: 36px;
  border-radius: 10px;
  display: grid;
  place-items: center;
  background: rgba(217, 119, 6, 0.14);
  color: #b45309;
  flex-shrink: 0;
}
.unlock-title h3 {
  margin: 0;
  font-size: 16px;
  color: #2c2824;
}
.unlock-title p {
  margin: 2px 0 0;
  font-size: 12px;
  color: #8a8175;
}
.unlock-warning {
  margin-top: 12px;
  display: flex;
  gap: 8px;
  align-items: flex-start;
  padding: 8px 10px;
  border-radius: 8px;
  background: rgba(245, 158, 11, 0.12);
  color: #b45309;
  font-size: 12px;
  line-height: 1.45;
}
.unlock-error {
  margin-top: 14px;
  display: flex;
  gap: 8px;
  align-items: center;
  padding: 8px 10px;
  border-radius: 8px;
  background: rgba(225, 29, 72, 0.1);
  color: #be123c;
  font-size: 12px;
}
.unlock-dialog input {
  display: block;
  width: 100%;
  box-sizing: border-box;
  margin-top: 12px;
  height: 40px;
  padding: 0 12px;
  border-radius: 9px;
  border: 1px solid #d6d3d1;
  background: #fafaf9;
  color: #2c2824;
  font-size: 14px;
  outline: none;
}
.unlock-dialog input:first-of-type {
  margin-top: 16px;
}
.unlock-dialog input:focus {
  border-color: #2f6f4e;
  background: #fff;
}
.unlock-actions {
  margin-top: 16px;
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
:global(.dark) .unlock-dialog {
  background: #1c1b19;
  border-color: rgba(255, 255, 255, 0.08);
}
:global(.dark) .unlock-title h3,
:global(.dark) .unlock-dialog input {
  color: #f3eee6;
}
:global(.dark) .unlock-dialog input {
  background: #262420;
  border-color: rgba(255, 255, 255, 0.12);
}
</style>
