<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useSessionStore } from '@/stores/session'
import { ApiError } from '@/api/client'
import { Lock, Shield } from 'lucide-vue-next'
import { t } from '@/i18n'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()

const username = ref('admin')
const password = ref('')
const loading = ref(false)
const errorMsg = ref('')

function resolvePostLoginTarget() {
  const next = route.query.next
  if (typeof next === 'string' && next.trim()) {
    if (next === 'admin') {
      return { name: 'admin-settings' as const }
    }
    if (next.startsWith('/') && !next.startsWith('//')) {
      return next
    }
  }
  return { name: 'admin-settings' as const }
}

async function onSubmit() {
  if (!username.value.trim() || !password.value) return
  loading.value = true
  errorMsg.value = ''
  try {
    await session.login(username.value.trim(), password.value)
    if (!session.isAdmin) {
      await session.logout()
      errorMsg.value = t('adminLogin.adminOnly')
      return
    }
    await router.replace(resolvePostLoginTarget())
  } catch (err) {
    if (err instanceof ApiError && err.status === 429) {
      const seconds = Number(err.data?.retryAfter) || 60
      errorMsg.value = t('adminLogin.tooMany', { seconds })
    } else if (err instanceof ApiError && err.code === 'INVALID_CREDENTIALS') {
      errorMsg.value = t('adminLogin.invalidCredentials')
    } else {
      errorMsg.value = err instanceof Error ? err.message : t('adminLogin.failed')
    }
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="min-h-full flex items-center justify-center bg-slate-100 dark:bg-zinc-950 p-4">
    <div class="w-full max-w-sm bg-white dark:bg-zinc-900 rounded-2xl shadow-xl border border-slate-200 dark:border-zinc-800 p-7 space-y-6">
      <div class="text-center space-y-2">
        <div class="w-12 h-12 mx-auto rounded-xl bg-emerald-600 text-white flex items-center justify-center shadow-md">
          <Shield class="w-6 h-6" />
        </div>
        <h1 class="text-xl font-bold text-slate-800 dark:text-zinc-100">GitNoteA</h1>
        <p class="text-sm font-medium text-slate-600 dark:text-zinc-300">{{ t('adminLogin.subtitle') }}</p>
        <p class="text-xs text-slate-400 dark:text-zinc-500">
          {{ t('adminLogin.hint') }}
        </p>
      </div>

      <div
        v-if="errorMsg"
        class="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-600 dark:text-rose-400 text-xs text-center break-words"
      >
        {{ errorMsg }}
      </div>

      <form class="space-y-4" @submit.prevent="onSubmit">
        <div class="space-y-1">
          <label class="text-xs font-medium text-slate-600 dark:text-zinc-400">{{ t('adminLogin.username') }}</label>
          <input
            v-model="username"
            type="text"
            autocomplete="username"
            required
            class="w-full px-3.5 py-2 text-sm rounded-lg border border-slate-300 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-950 focus:border-emerald-500 outline-none text-slate-800 dark:text-zinc-100"
          />
        </div>

        <div class="space-y-1">
          <label class="text-xs font-medium text-slate-600 dark:text-zinc-400">{{ t('adminLogin.password') }}</label>
          <input
            v-model="password"
            type="password"
            autocomplete="current-password"
            required
            :placeholder="t('adminLogin.passwordPlaceholder')"
            class="w-full px-3.5 py-2 text-sm rounded-lg border border-slate-300 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-950 focus:border-emerald-500 outline-none text-slate-800 dark:text-zinc-100"
          />
        </div>

        <button
          type="submit"
          :disabled="loading"
          class="w-full py-2.5 rounded-lg bg-emerald-600 hover:bg-emerald-500 disabled:opacity-50 text-white text-sm font-medium inline-flex items-center justify-center gap-1.5 shadow-sm transition-colors cursor-pointer"
        >
          <Lock class="w-4 h-4" />
          <span>{{ loading ? t('adminLogin.submitting') : t('adminLogin.submit') }}</span>
        </button>
      </form>

      <p class="text-center">
        <RouterLink
          :to="{ name: 'login' }"
          class="text-xs text-slate-400 dark:text-zinc-500 hover:text-slate-600 dark:hover:text-zinc-300 underline-offset-2 hover:underline transition-colors"
        >
          {{ t('adminLogin.withGit') }}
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
