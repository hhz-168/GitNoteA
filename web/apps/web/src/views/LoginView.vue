<script setup lang="ts">
import { ref, onMounted } from 'vue'
import { useRoute } from 'vue-router'
import { useSessionStore } from '@/stores/session'
import { webnoteApi } from '@/api/client'
import { apiUrl } from '@/platform'
import { t } from '@/i18n'
import type { OAuthProviderInfo } from '@webnote/shared-types'
import { GitBranch, Github, Server, AlertTriangle } from 'lucide-vue-next'
import BrandMark from '@/components/BrandMark.vue'

const session = useSessionStore()
const route = useRoute()

const providersLoading = ref(true)
const errorMsg = ref('')

const providers = ref<OAuthProviderInfo[]>([])
const gitAvailable = ref(true)
/** web 部署是否開放筆記服務；false 時僅提供授權服務，不顯示一般使用者登入入口 */
const noteServiceEnabled = ref(true)

onMounted(async () => {
  const qErr = route.query.error
  if (typeof qErr === 'string' && qErr.trim()) {
    errorMsg.value = qErr
  }
  try {
    const info = await webnoteApi.getAuthProviders()
    providers.value = info.providers ?? []
    gitAvailable.value = info.gitAvailable
    noteServiceEnabled.value = info.noteServiceEnabled !== false
  } catch (err) {
    if (!errorMsg.value) {
      errorMsg.value = err instanceof Error ? err.message : t('login.loadFailed')
    }
  } finally {
    providersLoading.value = false
  }
})

function loginWithProvider(p: OAuthProviderInfo) {
  session.clearLocalToken()
  window.location.href = apiUrl(`/auth/oauth/${encodeURIComponent(p.id)}/login`)
}

function providerBadge(type: string) {
  if (type === 'github') return 'GitHub'
  if (type === 'gitlab') return 'GitLab'
  return 'Gitea'
}
</script>

<template>
  <div class="min-h-full flex items-center justify-center bg-slate-100 dark:bg-zinc-950 p-4">
    <div class="w-full max-w-sm bg-white dark:bg-zinc-900 rounded-2xl shadow-xl border border-slate-200 dark:border-zinc-800 p-7 space-y-6">
      <div class="text-center space-y-2">
        <BrandMark class="w-12 h-12 mx-auto shadow-md" />
        <h1 class="text-xl font-bold text-slate-800 dark:text-zinc-100">GitNoteA</h1>
        <p class="text-xs text-slate-400 dark:text-zinc-500">
          {{ t('login.tagline') }}
        </p>
      </div>

      <div
        v-if="errorMsg"
        class="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-600 dark:text-rose-400 text-xs text-center break-words"
      >
        {{ errorMsg }}
      </div>

      <!-- 僅提供授權服務：不顯示任何登入入口（管理員由書籤直接進 /login/admin） -->
      <div
        v-if="!providersLoading && !noteServiceEnabled"
        class="p-4 rounded-xl bg-slate-50 dark:bg-zinc-800/60 border border-slate-200 dark:border-zinc-700 text-xs text-slate-600 dark:text-zinc-300 space-y-2"
        data-testid="login-auth-only"
      >
        <p class="font-medium text-slate-700 dark:text-zinc-200">{{ t('login.authOnlyTitle') }}</p>
        <p class="leading-relaxed">{{ t('login.authOnlyDesc') }}</p>
      </div>

      <!-- OAuth Providers -->
      <div v-if="!providersLoading && noteServiceEnabled && providers.length > 0" class="space-y-2.5">
        <div
          v-if="!gitAvailable"
          class="p-2.5 rounded-lg bg-amber-500/10 border border-amber-500/25 text-amber-700 dark:text-amber-300 text-xs flex items-start gap-2"
        >
          <AlertTriangle class="w-4 h-4 shrink-0 mt-0.5" />
          <span>{{ t('login.gitUnavailable') }}</span>
        </div>

        <button
          v-for="p in providers"
          :key="p.id"
          type="button"
          :disabled="!gitAvailable"
          class="w-full py-2.5 px-3.5 rounded-lg border border-slate-300 dark:border-zinc-700 bg-white dark:bg-zinc-800/80 hover:bg-slate-50 dark:hover:bg-zinc-800 disabled:opacity-50 text-slate-800 dark:text-zinc-100 text-sm font-medium inline-flex items-center justify-between transition-colors cursor-pointer"
          @click="loginWithProvider(p)"
        >
          <span class="inline-flex items-center gap-2">
            <Github v-if="p.type === 'github'" class="w-4 h-4" />
            <GitBranch v-else-if="p.type === 'gitlab'" class="w-4 h-4 text-orange-500" />
            <Server v-else class="w-4 h-4 text-emerald-600" />
            <span>{{ t('login.withProvider', { provider: p.name }) }}</span>
          </span>
          <span class="text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-zinc-900 text-slate-500 dark:text-zinc-400">
            {{ providerBadge(p.type) }}
          </span>
        </button>
      </div>

      <div
        v-if="!providersLoading && noteServiceEnabled && providers.length === 0"
        class="p-3 rounded-lg bg-slate-50 dark:bg-zinc-800/60 border border-slate-200 dark:border-zinc-700 text-slate-600 dark:text-zinc-300 text-xs text-center space-y-2"
      >
        <p>{{ t('login.noProvider') }}</p>
        <RouterLink
          :to="{ name: 'login-admin' }"
          class="inline-block text-emerald-700 dark:text-emerald-400 font-medium underline-offset-2 hover:underline"
        >
          {{ t('login.admin') }}
        </RouterLink>
      </div>

      <p
        v-if="!providersLoading && noteServiceEnabled && providers.length > 0"
        class="text-center pt-1"
      >
        <RouterLink
          :to="{ name: 'login-admin' }"
          class="text-xs text-slate-400 dark:text-zinc-500 hover:text-slate-600 dark:hover:text-zinc-300 underline-offset-2 hover:underline transition-colors"
        >
          {{ t('login.admin') }}
        </RouterLink>
      </p>

      <p class="pt-2 text-center border-t border-slate-100 dark:border-zinc-800">
        <a
          href="https://haofutech.com/"
          target="_blank"
          rel="noopener"
          class="text-[11px] text-slate-400 dark:text-zinc-500 hover:text-slate-600 dark:hover:text-zinc-300 underline-offset-2 hover:underline transition-colors"
        >
          {{ t('login.poweredBy') }}
        </a>
      </p>
    </div>
  </div>
</template>
