<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import type { ShareSession } from '@/api/shareSource'
import NoteWorkbenchView from '@/views/NoteWorkbenchView.vue'

// /s/:token（公開）與 /shared/:id（登入後授權）都掛同一套工作台，只換資料通道並進入唯讀
const route = useRoute()
const share = computed<ShareSession>(() => ({
  kind: route.name === 'share-public' ? 'public' : 'shared',
  key: String(route.params.tokenOrId || '')
}))
</script>

<template>
  <NoteWorkbenchView :key="`${share.kind}:${share.key}`" :share="share" />
</template>
