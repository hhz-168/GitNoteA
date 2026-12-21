<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  useMessage,
  NModal,
  NRadioGroup,
  NRadio,
  NSelect,
  NInput,
  NButton,
  NTag,
  NAlert
} from 'naive-ui'
import { Check, Copy, ExternalLink, Link2, Trash2 } from 'lucide-vue-next'
import type { CreateSharePayload, ShareAccess, ShareInfo, ShareTargetType } from '@webnote/shared-types'
import { webnoteApi, ApiError } from '@/api/client'
import { t } from '@/i18n'
import { useSessionStore } from '@/stores/session'
import {
  rememberPublicUrl,
  forgetPublicUrl,
  absoluteUrl,
  sharedReaderUrl,
  resolveShareUrl as resolveShareUrlShared,
  copyToClipboard
} from '@/utils/shareLinks'

const props = defineProps<{
  show: boolean
  targetType: ShareTargetType
  targetPath: string
}>()

const emit = defineEmits<{
  (e: 'update:show', v: boolean): void
}>()

const message = useMessage()
const session = useSessionStore()

const access = ref<ShareAccess>('public')
const creating = ref(false)
const loading = ref(false)
const owned = ref<ShareInfo[]>([])
const crossUser = ref(false)
/** 剛建立的公開連結（完整 URL）；refresh 後仍保留 */
const createdPublicUrl = ref('')
/** 剛建立的指定對象閱讀連結 */
const createdSharedUrl = ref('')
const lastCreatedId = ref('')
const copiedKey = ref('')
const selectedLogins = ref<string[]>([])
const selectedGroupIds = ref<string[]>([])
const loginOptions = ref<{ label: string; value: string }[]>([])
const groupOptions = ref<{ label: string; value: string }[]>([])
const loginQuery = ref('')

const title = computed(() =>
  t(props.targetType === 'note' ? 'share.titleNote' : 'share.titleNotebook', {
    path: props.targetPath
  })
)

const relatedShares = computed(() =>
  owned.value.filter(
    (s) =>
      !s.revoked &&
      s.targetType === props.targetType &&
      s.targetPath === props.targetPath &&
      s.workspaceId === (session.workspace?.id || 'local')
  )
)

const canCrossUser = computed(() => crossUser.value && session.mode === 'oauth')

const successBannerUrl = computed(() => createdPublicUrl.value || createdSharedUrl.value)

const successBannerKind = computed<'public' | 'shared' | null>(() => {
  if (createdPublicUrl.value) return 'public'
  if (createdSharedUrl.value) return 'shared'
  return null
})

watch(
  () => props.show,
  (v) => {
    if (v) {
      createdPublicUrl.value = ''
      createdSharedUrl.value = ''
      lastCreatedId.value = ''
      copiedKey.value = ''
      selectedLogins.value = []
      selectedGroupIds.value = []
      access.value = 'public'
      void refresh()
    }
  }
)

onMounted(() => {
  if (props.show) void refresh()
})

function resolveShareUrl(s: ShareInfo): { url: string; kind: 'public' | 'shared'; hint?: string } | null {
  const resolved = resolveShareUrlShared(s)
  if (resolved) return resolved
  // 剛建立的公開連結：明文還留在本機狀態，尚未寫入快取時補上
  if (lastCreatedId.value === s.id && createdPublicUrl.value) {
    return { url: createdPublicUrl.value, kind: 'public' }
  }
  return null
}

async function refresh() {
  loading.value = true
  try {
    const [shares, groups] = await Promise.all([
      webnoteApi.listOwnedShares(),
      canLoadGroups() ? webnoteApi.listShareGroups() : Promise.resolve({ items: [] })
    ])
    owned.value = shares.items
    crossUser.value = shares.crossUserSharingEnabled
    groupOptions.value = groups.items.map((g) => ({ label: g.name, value: g.id }))
    if (!canCrossUser.value) access.value = 'public'
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('share.loadFailed'))
  } finally {
    loading.value = false
  }
}

function canLoadGroups() {
  return session.mode === 'oauth' && session.authEnabled
}

async function searchUsers(q: string) {
  loginQuery.value = q
  try {
    const res = await webnoteApi.listShareUsers(q)
    loginOptions.value = res.items.map((u) => ({
      label: u.displayName ? t('share.userOption', { login: u.login, name: u.displayName }) : u.login,
      value: u.login
    }))
  } catch {
    loginOptions.value = []
  }
}

async function createShare() {
  if (props.targetPath.startsWith('_private')) {
    message.error(t('share.privateDenied'))
    return
  }
  const payload: CreateSharePayload = {
    targetType: props.targetType,
    targetPath: props.targetPath,
    access: access.value
  }
  if (access.value === 'users') {
    if (!selectedLogins.value.length) {
      message.warning(t('share.pickUser'))
      return
    }
    payload.logins = selectedLogins.value
  }
  if (access.value === 'groups') {
    if (!selectedGroupIds.value.length) {
      message.warning(t('share.pickGroup'))
      return
    }
    payload.groupIds = selectedGroupIds.value
  }
  creating.value = true
  copiedKey.value = ''
  try {
    const info = await webnoteApi.createShare(payload)
    lastCreatedId.value = info.id
    createdPublicUrl.value = ''
    createdSharedUrl.value = ''

    if (info.access === 'public' && (info.token || info.publicUrl)) {
      const url = info.publicUrl
        ? absoluteUrl(info.publicUrl)
        : absoluteUrl(`/s/${encodeURIComponent(info.token!)}`)
      createdPublicUrl.value = url
      rememberPublicUrl(info.id, url)
      message.success(t('share.publicCreated'))
    } else {
      createdSharedUrl.value = sharedReaderUrl(info.id)
      message.success(t('share.sharedCreated'))
    }
    await refresh()
  } catch (err) {
    message.error(err instanceof ApiError ? err.message : t('share.createFailed'))
  } finally {
    creating.value = false
  }
}

async function revoke(id: string) {
  try {
    await webnoteApi.revokeShare(id)
    if (lastCreatedId.value === id) {
      createdPublicUrl.value = ''
      createdSharedUrl.value = ''
      lastCreatedId.value = ''
    }
    forgetPublicUrl(id)
    message.success(t('share.revoked'))
    await refresh()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('share.revokeFailed'))
  }
}

async function copyUrl(url: string, key: string) {
  if (!(await copyToClipboard(url))) {
    message.error(t('share.copyFailed'))
    return
  }
  copiedKey.value = key
  message.success(t('share.copied'))
  window.setTimeout(() => {
    if (copiedKey.value === key) copiedKey.value = ''
  }, 2000)
}

function accessLabel(a: ShareAccess) {
  if (a === 'public') return t('share.access.public')
  if (a === 'users') return t('share.access.users')
  return t('share.access.groups')
}

function groupNames(ids?: string[]) {
  if (!ids?.length) return ''
  const map = new Map(groupOptions.value.map((g) => [g.value, g.label]))
  return ids.map((id) => map.get(id) || id).join(t('share.listSeparator'))
}
</script>

<template>
  <NModal
    :show="show"
    preset="card"
    :title="title"
    style="width: min(560px, 94vw)"
    :mask-closable="true"
    @update:show="emit('update:show', $event)"
  >
    <div class="space-y-5 text-sm">
      <NAlert type="info" :bordered="false" class="text-xs">
        {{ t('share.intro') }}
      </NAlert>

      <!-- 建立成功：立刻顯示可複製連結 -->
      <div
        v-if="successBannerKind"
        class="rounded-lg border border-emerald-300 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/50 p-3.5 space-y-3"
      >
        <div class="flex items-center gap-2 text-emerald-800 dark:text-emerald-200 font-semibold text-sm">
          <Check class="w-4 h-4 shrink-0" />
          <span>
            {{ successBannerKind === 'public' ? t('share.publicCreated') : t('share.bannerSharedCreated') }}
          </span>
        </div>
        <p class="text-xs text-emerald-700/90 dark:text-emerald-300/90">
          <template v-if="successBannerKind === 'public'">
            {{ t('share.bannerCopyNow') }}
          </template>
          <template v-else>{{ t('share.bannerSendIt') }}</template>
        </p>
        <div class="flex flex-col gap-2 sm:flex-row sm:items-center">
          <NInput
            :value="successBannerUrl"
            readonly
            size="medium"
            class="flex-1 font-mono text-xs"
            @focus="($event.target as HTMLInputElement).select()"
          />
          <NButton
            type="primary"
            size="medium"
            class="shrink-0"
            @click="copyUrl(successBannerUrl, 'created')"
          >
            <template #icon>
              <Check v-if="copiedKey === 'created'" class="w-4 h-4" />
              <Copy v-else class="w-4 h-4" />
            </template>
            {{ copiedKey === 'created' ? t('share.copiedShort') : t('share.copyLink') }}
          </NButton>
        </div>
        <a
          :href="successBannerUrl"
          target="_blank"
          rel="noopener noreferrer"
          class="inline-flex items-center gap-1 text-xs text-emerald-700 dark:text-emerald-300 hover:underline"
        >
          <ExternalLink class="w-3.5 h-3.5" />
          {{ t('share.openNewTab') }}
        </a>
      </div>

      <div class="space-y-2">
        <div class="font-medium text-slate-700 dark:text-zinc-200">{{ t('share.accessType') }}</div>
        <NRadioGroup v-model:value="access" name="share-access">
          <div class="flex flex-wrap gap-3">
            <NRadio value="public">{{ t('share.accessPublicOption') }}</NRadio>
            <NRadio v-if="canCrossUser" value="users">{{ t('share.access.users') }}</NRadio>
            <NRadio v-if="canCrossUser" value="groups">{{ t('share.access.groups') }}</NRadio>
          </div>
        </NRadioGroup>
        <p v-if="!canCrossUser" class="text-xs text-amber-600 dark:text-amber-400">
          {{ t('share.localOnlyHint') }}
        </p>
      </div>

      <div v-if="access === 'users' && canCrossUser" class="space-y-2">
        <div class="font-medium text-slate-700 dark:text-zinc-200">{{ t('share.pickAccounts') }}</div>
        <NSelect
          v-model:value="selectedLogins"
          multiple
          filterable
          tag
          :options="loginOptions"
          :placeholder="t('share.searchLogin')"
          @search="searchUsers"
          @focus="searchUsers('')"
        />
      </div>

      <div v-if="access === 'groups' && canCrossUser" class="space-y-2">
        <div class="font-medium text-slate-700 dark:text-zinc-200">{{ t('share.pickGroups') }}</div>
        <NSelect
          v-model:value="selectedGroupIds"
          multiple
          :options="groupOptions"
          :placeholder="t('share.pickGroupsPlaceholder')"
        />
      </div>

      <div class="flex justify-end">
        <NButton type="primary" :loading="creating" @click="createShare">{{ t('share.create') }}</NButton>
      </div>

      <div class="space-y-2.5 border-t border-slate-200 dark:border-zinc-700 pt-4">
        <div class="font-medium text-slate-700 dark:text-zinc-200">{{ t('share.existing') }}</div>
        <div v-if="loading" class="text-xs text-slate-400">{{ t('share.loading') }}</div>
        <div v-else-if="!relatedShares.length" class="text-xs text-slate-400">{{ t('share.none') }}</div>
        <ul v-else class="space-y-3">
          <li
            v-for="s in relatedShares"
            :key="s.id"
            class="rounded-lg border border-slate-200 dark:border-zinc-700 px-3 py-2.5 space-y-2"
          >
            <div class="flex items-start gap-2">
              <Link2 class="w-4 h-4 mt-0.5 text-slate-400 shrink-0" />
              <div class="flex-1 min-w-0 space-y-1">
                <div class="flex flex-wrap items-center gap-1.5">
                  <NTag size="small" :bordered="false" type="success">{{ accessLabel(s.access) }}</NTag>
                  <span class="text-[11px] text-slate-400">{{ s.createdAt }}</span>
                </div>
                <div v-if="s.access === 'users' && s.logins?.length" class="text-xs text-slate-600 dark:text-zinc-300">
                  {{ t('share.recipients', { names: s.logins.join(t('share.listSeparator')) }) }}
                </div>
                <div v-else-if="s.access === 'groups' && s.groupIds?.length" class="text-xs text-slate-600 dark:text-zinc-300">
                  {{ t('share.groups', { names: groupNames(s.groupIds) }) }}
                </div>
              </div>
              <NButton size="small" quaternary type="error" @click="revoke(s.id)">
                <template #icon><Trash2 class="w-3.5 h-3.5" /></template>
                {{ t('share.revoke') }}
              </NButton>
            </div>

            <template v-for="link in [resolveShareUrl(s)]" :key="`${s.id}-link`">
              <template v-if="link">
                <div class="flex flex-col gap-2 sm:flex-row sm:items-center ps-6">
                  <NInput
                    :value="link.url"
                    readonly
                    size="small"
                    class="flex-1 font-mono text-[11px]"
                    @focus="($event.target as HTMLInputElement).select()"
                  />
                  <NButton
                    size="small"
                    type="primary"
                    secondary
                    class="shrink-0"
                    @click="copyUrl(link.url, s.id)"
                  >
                    <template #icon>
                      <Check v-if="copiedKey === s.id" class="w-3.5 h-3.5" />
                      <Copy v-else class="w-3.5 h-3.5" />
                    </template>
                    {{ copiedKey === s.id ? t('share.copiedShort') : t('share.copyLink') }}
                  </NButton>
                </div>
                <p v-if="link.hint" class="ps-6 text-[11px] text-slate-400">
                  {{ link.hint }}
                </p>
              </template>
              <p
                v-else-if="s.access === 'public'"
                class="ps-6 text-[11px] text-amber-600 dark:text-amber-400"
              >
                {{ t('share.publicLost') }}
              </p>
            </template>
          </li>
        </ul>
      </div>
    </div>
  </NModal>
</template>
