<script setup lang="ts">
import { Inbox, LoaderCircle, TriangleAlert } from 'lucide-vue-next'
defineProps<{ loading: boolean; error: string; empty?: boolean; emptyText?: string }>()
defineEmits<{ retry: [] }>()
</script>
<template>
  <div v-if="error" class="state-box error-box" role="alert">
    <TriangleAlert /><span>{{ error }}</span
    ><button @click="$emit('retry')">重试</button>
  </div>
  <div v-else-if="loading" class="state-box" role="status"><LoaderCircle class="spin" />正在加载…</div>
  <div v-else-if="empty" class="state-box">
    <Inbox /><span>{{ emptyText || '暂无记录' }}</span>
  </div>
  <slot v-else />
</template>
