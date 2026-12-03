<script setup lang="ts">
import { computed } from 'vue'
import { dateTime, gatewaySync, runtimeLabels, stale } from '../data'
import { useConfig } from '../stores'
import type { Runtime } from '../types'
const props = defineProps<{
  kind: 'management' | 'runtime' | 'sync'
  enabled?: boolean
  runtime?: Runtime | null
  version?: number
}>()
const config = useConfig()
const sync = computed(() => {
  const v = props.version
  const s = config.status
  if (!s || config.error || v == null) return { text: '同步未知', tone: 'muted' }
  const online = s.instances.filter(i => i.online)
  if (!online.length) return { text: '无在线网关', tone: 'muted' }
  if (v > s.published_version) return { text: '待发布', tone: 'warn' }
  const states = online.map(i => gatewaySync(i, v, s.version))
  if (states.includes('failed')) return { text: '应用失败', tone: 'bad' }
  if (states.every(state => state === 'applied')) return { text: '已应用', tone: 'good' }
  return { text: '待应用', tone: 'warn' }
})
</script>
<template>
  <span v-if="kind === 'management'" class="badge" :class="enabled ? 'good' : 'muted'">{{
    enabled ? '已启用' : '已禁用'
  }}</span>
  <template v-else-if="kind === 'runtime'">
    <span
      class="badge"
      :class="
        !runtime || runtime.status === 'unknown' || stale(runtime.observed_at)
          ? 'muted'
          : runtime.status === 'healthy'
            ? 'good'
            : 'warn'
      "
      >{{ runtime ? runtimeLabels[runtime.status] : '未知' }}</span
    >
    <small v-if="runtime" class="under"
      >{{ stale(runtime.observed_at) ? '采样已过期 · ' : '' }}{{ dateTime(runtime.observed_at) }}</small
    >
  </template>
  <template v-else
    ><span class="badge" :class="sync.tone">{{ sync.text }}</span
    ><small class="under mono">v{{ version ?? '—' }}</small></template
  >
</template>
