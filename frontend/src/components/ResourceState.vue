<script setup lang="ts">
import { computed, ref, watchEffect } from 'vue'
import { dateTime, gatewaySync, runtimeLabels, sampleStaleAt } from '../data'
import { useConfig } from '../stores'
import type { Runtime } from '../types'
const props = defineProps<{
  kind: 'management' | 'runtime' | 'sync'
  enabled?: boolean
  runtime?: Runtime | null
  version?: number
}>()
const config = useConfig()
const sampleExpired = ref(false)
const cooldownEnded = ref(false)

watchEffect((onCleanup) => {
  const sample = props.runtime
  if (!sample) return
  const staleAt = sampleStaleAt(sample.observed_at)
  const cooldownAt = sample.status === 'cooldown' && sample.cooldown_until ? Date.parse(sample.cooldown_until) : NaN
  let timer: number | undefined

  function update() {
    const now = Date.now()
    sampleExpired.value = now >= staleAt
    cooldownEnded.value = now >= cooldownAt
    const deadlines = [staleAt, cooldownAt].filter(time => time > now)
    if (deadlines.length) {
      // Browsers accept at most a signed 32-bit timeout, even for a distant cooldown.
      timer = window.setTimeout(update, Math.min(Math.min(...deadlines) - now, 2_147_483_647))
    }
  }

  update()
  onCleanup(() => window.clearTimeout(timer))
})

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
        !runtime || runtime.status === 'unknown' || sampleExpired
          ? 'muted'
          : runtime.status === 'healthy'
            ? 'good'
            : 'warn'
      "
      >{{ !runtime ? '未知' : cooldownEnded ? '冷却已结束，等待重新确认' : runtimeLabels[runtime.status] }}</span
    >
    <small v-if="runtime" class="under"
      >{{ sampleExpired ? '采样已过期 · ' : '' }}{{ dateTime(runtime.observed_at) }}</small
    >
  </template>
  <template v-else
    ><span class="badge" :class="sync.tone">{{ sync.text }}</span
    ><small class="under mono">v{{ version ?? '—' }}</small></template
  >
</template>
