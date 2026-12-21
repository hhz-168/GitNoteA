<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useMessage } from 'naive-ui'
import {
  ArrowLeft,
  Check,
  Copy,
  ExternalLink,
  FileText,
  FolderTree,
  Link2,
  RefreshCw,
  Search,
  Trash2
} from 'lucide-vue-next'
import type { ShareInfo } from '@webnote/shared-types'
import { webnoteApi } from '@/api/client'
import { t } from '@/i18n'
import { useSessionStore } from '@/stores/session'
import {
  absoluteUrl,
  copyToClipboard,
  forgetPublicUrl,
  rememberPublicUrl,
  resolveShareUrl
} from '@/utils/shareLinks'

type FilterKey = 'all' | 'public' | 'users' | 'groups' | 'revoked'

const router = useRouter()
const message = useMessage()
const session = useSessionStore()

const loading = ref(false)
const error = ref('')
const shares = ref<ShareInfo[]>([])
const filter = ref<FilterKey>('all')
const keyword = ref('')
const copiedKey = ref('')
const busyId = ref('')
/** 剛換發的公開連結（明文只存在記憶體，重新整理後消失） */
const freshLinks = ref<Record<string, string>>({})
const crossUserSharing = ref(false)

const filters = computed<Array<{ key: FilterKey; label: string }>>(() => [
  { key: 'all', label: t('share.filter.all') },
  { key: 'public', label: t('share.filter.public') },
  { key: 'users', label: t('share.filter.users') },
  { key: 'groups', label: t('share.filter.groups') },
  { key: 'revoked', label: t('share.filter.revoked') }
])

const counts = computed(() => {
  const c: Record<FilterKey, number> = { all: 0, public: 0, users: 0, groups: 0, revoked: 0 }
  for (const s of shares.value) {
    c.all += 1
    if (s.revoked) {
      c.revoked += 1
      continue
    }
    if (s.access === 'public') c.public += 1
    else if (s.access === 'users') c.users += 1
    else if (s.access === 'groups') c.groups += 1
  }
  return c
})

const visibleShares = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return shares.value.filter((s) => {
    if (filter.value === 'revoked') {
      if (!s.revoked) return false
    } else {
      if (s.revoked) return false
      if (filter.value !== 'all' && s.access !== filter.value) return false
    }
    if (!kw) return true
    return s.targetPath.toLowerCase().includes(kw)
  })
})

async function load() {
  loading.value = true
  error.value = ''
  try {
    const res = await webnoteApi.listOwnedShares()
    shares.value = res.items
    crossUserSharing.value = res.crossUserSharingEnabled
  } catch (err) {
    error.value = err instanceof Error ? err.message : t('share.manage.loadFailed')
  } finally {
    loading.value = false
  }
}

onMounted(load)

function accessLabel(s: ShareInfo): string {
  if (s.access === 'public') return t('share.filter.public')
  if (s.access === 'users') return t('share.access.users')
  return t('share.access.groups')
}

function targetLabel(s: ShareInfo): string {
  const name = s.targetPath.split('/').filter(Boolean).pop() ?? s.targetPath
  return s.targetType === 'note' ? name.replace(/\.md$/i, '') : name
}

function targetDir(s: ShareInfo): string {
  const parts = s.targetPath.split('/').filter(Boolean)
  if (parts.length <= 1) return s.targetType === 'note' ? t('note.rootNotebook') : ''
  return parts.slice(0, -1).join(' / ')
}

function shortTime(value: string): string {
  const raw = (value || '').trim()
  if (!raw) return ''
  return raw.replace('T', ' ').slice(0, 16)
}

function shareUrl(s: ShareInfo): string | null {
  const fresh = freshLinks.value[s.id]
  if (fresh) return fresh
  const resolved = resolveShareUrl(s)
  return resolved ? resolved.url : null
}

async function copyLink(s: ShareInfo) {
  const url = shareUrl(s)
  if (!url) {
    message.warning(t('share.manage.copyPlainLost'))
    return
  }
  if (!(await copyToClipboard(url))) {
    message.error(t('share.copyFailed'))
    return
  }
  copiedKey.value = s.id
  message.success(t('share.copied'))
  window.setTimeout(() => {
    if (copiedKey.value === s.id) copiedKey.value = ''
  }, 2000)
}

async function regenerate(s: ShareInfo) {
  const ok = window.confirm(
    t('share.manage.regenerateConfirm', { name: targetLabel(s) })
  )
  if (!ok) return
  busyId.value = s.id
  try {
    const info = await webnoteApi.regenerateShareToken(s.id)
    if (!info.token) {
      message.error(t('share.manage.noNewLink'))
      return
    }
    const url = absoluteUrl(info.publicUrl || `/s/${encodeURIComponent(info.token)}`)
    freshLinks.value = { ...freshLinks.value, [s.id]: url }
    rememberPublicUrl(s.id, url)
    await load()
    await copyToClipboard(url)
    message.success(t('share.manage.regenerated'))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('share.manage.regenerateFailed'))
  } finally {
    busyId.value = ''
  }
}

async function revoke(s: ShareInfo) {
  const ok = window.confirm(t('share.manage.revokeConfirm', { name: targetLabel(s) }))
  if (!ok) return
  busyId.value = s.id
  try {
    await webnoteApi.revokeShare(s.id)
    forgetPublicUrl(s.id)
    const next = { ...freshLinks.value }
    delete next[s.id]
    freshLinks.value = next
    await load()
    message.success(t('share.revoked'))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('share.revokeFailed'))
  } finally {
    busyId.value = ''
  }
}

function openShare(s: ShareInfo) {
  const url = shareUrl(s)
  if (!url) {
    message.warning(t('share.manage.noLink'))
    return
  }
  window.open(url, '_blank', 'noopener,noreferrer')
}

</script>

<template>
  <div class="h-full overflow-y-auto bg-slate-50 dark:bg-zinc-950 text-slate-900 dark:text-zinc-100">
    <header class="sticky top-0 z-10 h-12 px-3 flex items-center gap-2 border-b border-slate-200/80 dark:border-zinc-800 bg-white/90 dark:bg-zinc-900/90 backdrop-blur">
      <button
        type="button"
        class="btn btn-ghost btn-sm"
        @click="router.push('/')"
      >
        <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5" />
        <span>{{ t('share.manage.backToVault') }}</span>
      </button>
      <div class="h-4 w-px bg-slate-200 dark:bg-zinc-700" />
      <Link2 class="w-4 h-4 text-emerald-600" />
      <h1 class="text-sm font-bold tracking-tight">{{ t('share.manage.heading') }}</h1>
      <span class="text-xs text-slate-400">{{ t('share.manage.countLabel', { count: counts.all }) }}</span>
      <div class="flex-1" />
      <button
        type="button"
        class="btn btn-ghost btn-icon"
        :title="t('share.manage.reload')"
        :disabled="loading"
        @click="load()"
      >
        <RefreshCw class="w-4 h-4" :class="{ 'animate-spin': loading }" />
      </button>
    </header>

    <main class="max-w-5xl mx-auto px-4 py-5 space-y-4">
      <div class="flex flex-wrap items-center gap-2">
        <div class="flex flex-wrap gap-1.5">
          <button
            v-for="f in filters"
            :key="f.key"
            type="button"
            class="px-2.5 py-1 rounded-lg text-xs border cursor-pointer transition-colors"
            :class="
              filter === f.key
                ? 'border-emerald-500/60 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 font-semibold'
                : 'border-slate-200 dark:border-zinc-700 text-slate-600 dark:text-zinc-300 hover:bg-slate-100 dark:hover:bg-zinc-800'
            "
            @click="filter = f.key"
          >
            {{ f.label }}
            <span class="text-[10px] text-slate-400">{{ counts[f.key] }}</span>
          </button>
        </div>
        <div class="flex-1" />
        <div class="flex items-center gap-2 px-2.5 py-1 rounded-lg bg-white dark:bg-zinc-900 border border-slate-200 dark:border-zinc-700 min-w-[220px]">
          <Search class="w-3.5 h-3.5 text-slate-400 shrink-0" />
          <input
            v-model="keyword"
            type="text"
            :placeholder="t('share.manage.searchPlaceholder')"
            class="flex-1 min-w-0 bg-transparent outline-none text-xs"
          />
        </div>
      </div>

      <p v-if="!crossUserSharing" class="text-[11px] text-amber-600 dark:text-amber-400">
        {{ t('share.manage.localOnlyHint') }}
      </p>

      <div v-if="error" class="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 px-3 py-2 text-xs text-rose-700 dark:text-rose-300">
        {{ error }}
      </div>

      <div v-if="loading && shares.length === 0" class="py-16 text-center text-xs text-slate-400">
        {{ t('share.loading') }}
      </div>

      <div
        v-else-if="visibleShares.length === 0"
        class="rounded-xl border border-dashed border-slate-300 dark:border-zinc-700 py-16 text-center text-xs text-slate-400"
      >
        {{ shares.length === 0 ? t('share.manage.emptyAny') : t('share.manage.emptyFiltered') }}
      </div>

      <ul v-else class="space-y-2">
        <li
          v-for="s in visibleShares"
          :key="s.id"
          class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 px-3.5 py-3 space-y-2"
        >
          <div class="flex items-start gap-2.5">
            <component
              :is="s.targetType === 'note' ? FileText : FolderTree"
              class="w-4 h-4 mt-0.5 shrink-0 text-slate-400"
            />
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <span class="text-sm font-semibold truncate" :title="s.targetPath">
                  {{ targetLabel(s) }}
                </span>
                <span
                  class="px-1.5 py-0.5 rounded text-[10px] font-semibold"
                  :class="
                    s.access === 'public'
                      ? 'bg-sky-500/15 text-sky-700 dark:text-sky-300'
                      : 'bg-violet-500/15 text-violet-700 dark:text-violet-300'
                  "
                >
                  {{ accessLabel(s) }}
                </span>
                <span
                  v-if="s.revoked"
                  class="px-1.5 py-0.5 rounded bg-slate-200 dark:bg-zinc-700 text-[10px] font-semibold text-slate-600 dark:text-zinc-300"
                >
                  {{ t('share.manage.revokedBadge') }}
                </span>
              </div>
              <div class="mt-0.5 text-[11px] text-slate-400 truncate" :title="s.targetPath">
                {{ targetDir(s) }}<span v-if="targetDir(s)"> · </span
                >{{ s.targetType === 'note' ? t('share.manage.note') : t('share.manage.folder') }}
                · {{ t('share.manage.createdAtLabel', { time: shortTime(s.createdAt) }) }}
              </div>
              <div
                v-if="s.access === 'users' && s.logins?.length"
                class="mt-0.5 text-[11px] text-slate-500 dark:text-zinc-400 truncate"
              >
                {{ t('share.recipients', { names: s.logins.join(t('share.listSeparator')) }) }}
              </div>
              <div
                v-else-if="s.access === 'groups' && s.groupIds?.length"
                class="mt-0.5 text-[11px] text-slate-500 dark:text-zinc-400 truncate"
              >
                {{ t('share.groups', { names: t('share.manage.groupCount', { count: s.groupIds.length }) }) }}
              </div>
            </div>

            <div v-if="!s.revoked" class="flex items-center gap-1 shrink-0">
              <button
                type="button"
                class="btn btn-secondary btn-xs"
                :disabled="busyId === s.id"
                @click="copyLink(s)"
              >
                <Check v-if="copiedKey === s.id" class="w-3.5 h-3.5 text-emerald-600" />
                <Copy v-else class="w-3.5 h-3.5" />
                <span class="hidden sm:inline">{{
                  copiedKey === s.id ? t('share.copiedShort') : t('share.manage.copy')
                }}</span>
              </button>
              <button
                v-if="s.access === 'public'"
                type="button"
                class="btn btn-secondary btn-xs"
                :disabled="busyId === s.id"
                :title="t('share.manage.regenerateTitle')"
                @click="regenerate(s)"
              >
                <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': busyId === s.id }" />
                <span class="hidden sm:inline">{{ t('share.manage.regenerate') }}</span>
              </button>
              <button
                v-if="shareUrl(s)"
                type="button"
                class="btn btn-ghost btn-icon"
                :title="t('share.manage.openLink')"
                @click="openShare(s)"
              >
                <ExternalLink class="w-3.5 h-3.5" />
              </button>
              <button
                type="button"
                class="btn btn-danger-ghost btn-xs"
                :disabled="busyId === s.id"
                @click="revoke(s)"
              >
                <Trash2 class="w-3.5 h-3.5" />
                <span class="hidden sm:inline">{{ t('share.revoke') }}</span>
              </button>
            </div>
          </div>

          <div
            v-if="!s.revoked && s.access === 'public'"
            class="ps-6 text-[11px]"
            :class="shareUrl(s) ? 'text-slate-400' : 'text-amber-600 dark:text-amber-400'"
          >
            <template v-if="shareUrl(s)">
              <span class="font-mono break-all">{{ shareUrl(s) }}</span>
            </template>
            <template v-else>{{ t('share.manage.lostPlain') }}</template>
          </div>
        </li>
      </ul>

      <p class="text-[11px] text-slate-400 pt-2">
        {{ t('share.manage.footer') }}
      </p>
    </main>
  </div>
</template>
