<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  Activity,
  ArrowDownLeft,
  ArrowUpRight,
  ChartNoAxesCombined,
  CircleCheck,
  RefreshCw,
} from 'lucide-vue-next'
import { api } from '../api'
import { number, usePolling, useRemote } from '../data'
import { useConfig } from '../stores'
import type { Usage } from '../types'
import ConfigPanel from '../components/ConfigPanel.vue'
import ListState from '../components/ListState.vue'
import Trend from '../components/Trend.vue'
import RuntimePanel from '../components/RuntimePanel.vue'
const days = ref(7)
function range() {
  const from = new Date()
  from.setUTCDate(from.getUTCDate() - days.value + 1)
  from.setUTCHours(0, 0, 0, 0)
  return { from: from.toISOString(), to: new Date().toISOString() }
}
const { data, loading, error, refresh } = useRemote(
  () => api.get<Usage>('/usage', range()),
  () => [days.value],
)
const config = useConfig()
function refreshOverview() {
  void refresh()
  void config.refresh()
}
usePolling(() => void refresh(true))
const cards = computed(() => {
  const u = data.value
  return [
    {
      label: '总请求数',
      value: number(u?.requests),
      icon: Activity,
      sub: `上游报错 ${number(u?.upstream_errors)}`,
    },
    {
      label: '成功率',
      value: u?.requests ? `${((100 * u.succeeded) / u.requests).toFixed(1)}%` : '—',
      icon: CircleCheck,
      sub: `成功 ${number(u?.succeeded)} 次`,
    },
    {
      label: '输入 Token',
      value: number(u?.input_tokens),
      icon: ArrowDownLeft,
      sub: `缓存读取 ${number(u?.cache_read_tokens)}`,
    },
    {
      label: '输出 Token',
      value: number(u?.output_tokens),
      icon: ArrowUpRight,
      sub: `缓存写入 ${number(u?.cache_write_tokens)}`,
    },
  ]
})
</script>
<template>
  <div class="page-head">
    <h1>团体总览</h1>
    <div class="actions">
      <select v-model.number="days" aria-label="统计范围">
        <option :value="7">近 7 天</option>
        <option :value="30">近 30 天</option>
        <option :value="90">近 90 天</option></select
      ><button
        aria-label="刷新总览"
        title="刷新总览"
        class="icon"
        @click="refreshOverview"
      >
        <RefreshCw />
      </button>
    </div>
  </div>
  <ListState :loading="loading" :error="error" @retry="refresh()"
    ><template v-if="data">
      <div class="metrics">
        <div v-for="k in cards" :key="k.label" class="metric">
          <span><component :is="k.icon" />{{ k.label }}</span
          ><strong>{{ k.value }}</strong
          ><small>{{ k.sub }}</small>
        </div>
      </div>
      <section class="section">
        <div class="section-head">
          <h2><ChartNoAxesCombined />请求趋势</h2>
          <small>按日 · UTC</small>
        </div>
        <Trend v-if="data.trend.length" :rows="data.trend" />
        <div v-else class="empty-line">所选时段暂无请求</div>
        <div class="footnote">
          用量来源 <span>实报 {{ number(data.reported) }}</span
          ><span>估算 {{ number(data.estimated) }}</span
          ><span>缺失 {{ number(data.missing) }}</span>
        </div>
      </section>
    </template></ListState
  ><ConfigPanel /><RuntimePanel />
</template>
