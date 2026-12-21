<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ApiError, webnoteApi } from '@/api/client'
import { useSessionStore } from '@/stores/session'
import { forgetPairCode, readPairCode, rememberPairCode } from '@/api/servicePairing'
import { apiUrl } from '@/platform'
import { t } from '@/i18n'
import type { OAuthProviderInfo } from '@webnote/shared-types'
import {
  AlertTriangle,
  CheckCircle2,
  GitBranch,
  Github,
  Link2,
  Loader2,
  LogIn,
  Server,
  X
} from 'lucide-vue-next'
import BrandMark from '@/components/BrandMark.vue'

/**
 * git-note service 的桌面配對授權頁。
 *
 * 桌面端開啟 `{service}/desktop/pair#code=...`；使用者在這裡登入並確認後，
 * service 會把目前帳號已連結的 Git 憑證放進一次性配對碼，桌面端輪詢取回。
 * 配對碼放在 fragment，只存在瀏覽器端與短效 sessionStorage。
 */

const router = useRouter()
const session = useSessionStore()

const code = ref('')
const phase = ref<'idle' | 'authorizing' | 'done' | 'error'>('idle')
const errorMsg = ref('')
const closeHint = ref(false)

const providers = ref<OAuthProviderInfo[]>([])
const providersLoading = ref(true)

const accountLabel = computed(() => {
  if (session.loginName) return `@${session.loginName}`
  return session.username && session.username !== 'local' ? session.username : ''
})

const currentProvider = computed(() => session.provider ?? null)

function isCurrentProvider(p: OAuthProviderInfo): boolean {
  return Boolean(currentProvider.value && currentProvider.value.id === p.id)
}

function providerIcon(type: string) {
  if (type === 'github') return Github
  if (type === 'gitlab') return GitBranch
  return Server
}

function providerBadge(type: string) {
  if (type === 'github') return 'GitHub'
  if (type === 'gitlab') return 'GitLab'
  return 'Gitea'
}

function parseHashCode(): string {
  const hash = window.location.hash.startsWith('#') ? window.location.hash.slice(1) : ''
  if (!hash) return ''
  return new URLSearchParams(hash).get('code') ?? ''
}

function stripHash(): void {
  try {
    window.history.replaceState(null, '', window.location.pathname + window.location.search)
  } catch {
    // ignore
  }
}

onMounted(async () => {
  const fromHash = parseHashCode()
  if (fromHash) {
    rememberPairCode(fromHash)
    code.value = fromHash
    stripHash()
  } else {
    code.value = readPairCode()
  }

  try {
    const info = await webnoteApi.getAuthProviders()
    providers.value = info.providers ?? []
  } catch {
    providers.value = []
  } finally {
    providersLoading.value = false
  }
})

async function authorize(): Promise<void> {
  if (!code.value) {
    phase.value = 'error'
    errorMsg.value = t('pair.missingCodeError')
    return
  }
  phase.value = 'authorizing'
  errorMsg.value = ''
  try {
    await webnoteApi.authorizeDesktopPair(code.value)
    forgetPairCode()
    phase.value = 'done'
  } catch (err) {
    phase.value = 'error'
    if (err instanceof ApiError) {
      errorMsg.value = err.message
    } else {
      errorMsg.value = err instanceof Error ? err.message : t('pair.failed')
    }
  }
}

/** 改用指定的 Git 平台登入（例如 GitHub／GitLab／Gitea）；配對碼保留在 sessionStorage，
 *  授權完成後路由守衛會自動帶回本頁。 */
function loginWithProvider(p: OAuthProviderInfo): void {
  if (code.value) rememberPairCode(code.value)
  session.clearLocalToken()
  // pair=1：即使站台關閉筆記服務，也允許為桌面配對完成授權登入。
  window.location.href = apiUrl(`/auth/oauth/${encodeURIComponent(p.id)}/login?pair=1`)
}

function goLogin(): void {
  // 配對碼已存在 sessionStorage；登入完成後路由守衛會帶回本頁。
  void router.push({ name: 'login' })
}

function cancel(): void {
  forgetPairCode()
  if (session.authenticated) {
    void router.push({ name: 'workbench' })
    return
  }
  void router.push({ name: 'login' })
}

/** 嘗試關閉分頁；多數瀏覽器不允許指令碼關閉使用者自行開啟的分頁，失敗時顯示提示。 */
function closePage(): void {
  closeHint.value = false
  window.close()
  window.setTimeout(() => {
    if (!window.closed) closeHint.value = true
  }, 200)
}
</script>

<template>
  <div class="min-h-full flex items-center justify-center bg-slate-100 dark:bg-zinc-950 p-4">
    <div
      class="relative w-full max-w-md bg-white dark:bg-zinc-900 rounded-2xl shadow-xl border border-slate-200 dark:border-zinc-800 p-7 space-y-5"
    >
      <button
        type="button"
        class="absolute top-3 right-3 p-1.5 rounded-lg text-slate-400 hover:text-slate-600 hover:bg-slate-100 dark:text-zinc-500 dark:hover:text-zinc-300 dark:hover:bg-zinc-800 cursor-pointer"
        :aria-label="t('pair.closePage')"
        :title="t('pair.closePage')"
        @click="closePage"
      >
        <X class="w-4 h-4" />
      </button>

      <div class="text-center space-y-2">
        <BrandMark class="w-12 h-12 mx-auto shadow-md" />
        <h1 class="text-xl font-bold text-slate-800 dark:text-zinc-100">{{ t('pair.title') }}</h1>
        <p class="text-xs text-slate-400 dark:text-zinc-500">
          {{ t('pair.intro') }}
        </p>
      </div>

      <!-- 缺少配對碼 -->
      <div
        v-if="!code"
        class="p-4 rounded-xl bg-amber-500/10 border border-amber-500/25 text-amber-800 dark:text-amber-200 text-xs flex items-start gap-2.5"
      >
        <AlertTriangle class="w-4 h-4 shrink-0 mt-0.5" />
        <span>{{ t('pair.missingCode') }}</span>
      </div>

      <!-- 未登入 -->
      <template v-else-if="!session.authenticated">
        <div class="p-4 rounded-xl bg-slate-50 dark:bg-zinc-800/60 border border-slate-200 dark:border-zinc-700 text-xs text-slate-600 dark:text-zinc-300 space-y-1">
          <p>{{ t('pair.needLogin') }}</p>
        </div>
        <div v-if="providers.length > 0" class="space-y-2">
          <p class="text-[11px] text-slate-500 dark:text-zinc-400">{{ t('pair.chooseProvider') }}</p>
          <button
            v-for="p in providers"
            :key="p.id"
            type="button"
            class="w-full py-2.5 px-3.5 rounded-xl border border-slate-300 dark:border-zinc-700 bg-white dark:bg-zinc-800/80 hover:bg-slate-50 dark:hover:bg-zinc-800 text-slate-800 dark:text-zinc-100 text-sm font-medium inline-flex items-center justify-between transition-colors cursor-pointer"
            @click="loginWithProvider(p)"
          >
            <span class="inline-flex items-center gap-2">
              <component :is="providerIcon(p.type)" class="w-4 h-4" />
              <span>{{ t('pair.loginWithProvider', { provider: p.name }) }}</span>
            </span>
            <span class="text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-zinc-900 text-slate-500 dark:text-zinc-400">
              {{ providerBadge(p.type) }}
            </span>
          </button>
        </div>
        <button
          v-else
          type="button"
          class="w-full px-4 py-2.5 rounded-xl text-sm font-semibold text-white bg-emerald-600 hover:bg-emerald-700 inline-flex items-center justify-center gap-2 cursor-pointer"
          :disabled="providersLoading"
          @click="goLogin"
        >
          <LogIn class="w-4 h-4" />
          <span>{{ t('pair.goLogin') }}</span>
        </button>
      </template>

      <!-- 已登入：確認授權 -->
      <template v-else>
        <div class="p-4 rounded-xl bg-emerald-500/10 border border-emerald-500/25 text-emerald-800 dark:text-emerald-200 text-xs space-y-1">
          <p class="font-medium inline-flex items-center gap-1.5 flex-wrap">
            <Link2 class="w-4 h-4 shrink-0" />
            <span>
              {{ t('pair.signedInAs', { name: session.username || t('pair.signedInFallback') }) }}
            </span>
            <span v-if="accountLabel" class="text-emerald-700/70 dark:text-emerald-300/70">{{ accountLabel }}</span>
          </p>
          <p v-if="currentProvider" class="text-emerald-700/80 dark:text-emerald-300/80">
            {{ t('pair.signedInProvider', { provider: currentProvider.name }) }}
          </p>
          <p>{{ t('pair.grantBody') }}</p>
        </div>

        <div
          v-if="errorMsg"
          class="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-600 dark:text-rose-400 text-xs break-words flex items-start gap-2"
        >
          <AlertTriangle class="w-4 h-4 shrink-0 mt-0.5" />
          <span>{{ errorMsg }}</span>
        </div>

        <div v-if="phase !== 'done'" class="flex items-center gap-2">
          <button
            type="button"
            :disabled="phase === 'authorizing'"
            class="flex-1 px-4 py-2.5 rounded-xl text-sm font-semibold text-white bg-emerald-600 hover:bg-emerald-700 disabled:opacity-50 inline-flex items-center justify-center gap-2 cursor-pointer"
            @click="authorize"
          >
            <Loader2 v-if="phase === 'authorizing'" class="w-4 h-4 animate-spin" />
            <CheckCircle2 v-else class="w-4 h-4" />
            <span>{{ phase === 'authorizing' ? t('pair.authorizing') : t('pair.allow') }}</span>
          </button>
          <button
            type="button"
            class="px-4 py-2.5 rounded-xl text-sm border border-slate-300 dark:border-zinc-700 text-slate-600 dark:text-zinc-300 hover:bg-slate-50 dark:hover:bg-zinc-800 inline-flex items-center gap-1.5 cursor-pointer"
            @click="cancel"
          >
            <X class="w-4 h-4" />
            <span>{{ t('common.cancel') }}</span>
          </button>
        </div>

        <!-- 已登入但想改用其他 Git 平台（GitHub／GitLab／Gitea） -->
        <div v-if="phase !== 'done' && providers.length > 0" class="pt-1 space-y-2 border-t border-slate-100 dark:border-zinc-800">
          <p class="pt-3 text-[11px] text-slate-500 dark:text-zinc-400">{{ t('pair.switchProvider') }}</p>
          <button
            v-for="p in providers"
            :key="p.id"
            type="button"
            :disabled="phase === 'authorizing'"
            class="w-full py-2 px-3 rounded-xl border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-800/60 hover:bg-slate-50 dark:hover:bg-zinc-800 disabled:opacity-50 text-slate-700 dark:text-zinc-200 text-xs font-medium inline-flex items-center justify-between transition-colors cursor-pointer"
            @click="loginWithProvider(p)"
          >
            <span class="inline-flex items-center gap-2">
              <component :is="providerIcon(p.type)" class="w-3.5 h-3.5" />
              <span>{{ t('pair.loginWithProvider', { provider: p.name }) }}</span>
            </span>
            <span
              v-if="isCurrentProvider(p)"
              class="text-[10px] px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-700 dark:text-emerald-300"
            >
              {{ t('pair.currentProvider') }}
            </span>
            <span
              v-else
              class="text-[10px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-zinc-900 text-slate-500 dark:text-zinc-400"
            >
              {{ providerBadge(p.type) }}
            </span>
          </button>
        </div>
      </template>

      <!-- 完成 -->
      <div
        v-if="phase === 'done'"
        class="p-4 rounded-xl bg-emerald-500/10 border border-emerald-500/25 text-emerald-800 dark:text-emerald-200 text-xs space-y-1"
      >
        <p class="font-semibold inline-flex items-center gap-1.5">
          <CheckCircle2 class="w-4 h-4" />
          <span>{{ t('pair.done') }}</span>
        </p>
        <p>{{ t('pair.doneBody') }}</p>
      </div>

      <button
        v-if="phase === 'done'"
        type="button"
        class="w-full px-4 py-2.5 rounded-xl text-sm font-semibold text-white bg-emerald-600 hover:bg-emerald-700 inline-flex items-center justify-center gap-2 cursor-pointer"
        @click="closePage"
      >
        <X class="w-4 h-4" />
        <span>{{ t('pair.closePage') }}</span>
      </button>

      <p v-if="closeHint" class="text-[11px] text-center text-slate-500 dark:text-zinc-400">
        {{ t('pair.closeHint') }}
      </p>
    </div>
  </div>
</template>
