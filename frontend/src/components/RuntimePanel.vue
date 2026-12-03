<script setup lang="ts">
import { ref } from 'vue'
import { Activity } from 'lucide-vue-next'
import { api } from '../api'
import { dateTime, runtimeLabels, usePage, usePolling, useRemote } from '../data'
import type { Runtime, RuntimeStatus } from '../types'
import ListState from './ListState.vue'
import Pager from './Pager.vue'
type Totals = Record<RuntimeStatus, number>
interface Observation extends Runtime {
  resource_id: string
  resource_type: 'pool' | 'account'
  instance_id: string
}
const kind = ref('')
function refreshRuntime() {
  void summary.refresh()
  void refresh()
}
const summary = useRemote(() => api.get<{ pools: Totals; accounts: Totals }>('/runtime/summary'))
const { data, loading, error, page, size, refresh } = usePage<Observation>(
  '/runtime/history',
  () => ({ resource_type: kind.value || undefined }),
  6,
)
usePolling(() => {
  void summary.refresh(true)
  void refresh(true)
})
</script>
<template>
  <section class="section">
    <div class="section-head">
      <h2><Activity />资源运行状态</h2>
      <button
        @click="refreshRuntime"
      >
        刷新状态
      </button>
    </div>
    <ListState :loading="summary.loading.value" :error="summary.error.value" @retry="summary.refresh()"
      ><div v-if="summary.data.value" class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>资源</th>
              <th v-for="label in runtimeLabels" :key="label">{{ label }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="type in ['pools', 'accounts'] as const" :key="type">
              <th>{{ type === 'pools' ? '站点' : '账号' }}</th>
              <td v-for="(_, s) in runtimeLabels" :key="s">{{ summary.data.value[type][s] ?? '—' }}</td>
            </tr>
          </tbody>
        </table>
      </div></ListState
    >
    <div class="section-head sub-head">
      <h3>运行状态变更</h3>
      <select v-model="kind" aria-label="运行资源类型">
        <option value="">全部资源</option>
        <option value="pool">站点</option>
        <option value="account">账号</option>
      </select>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="暂无运行状态变更"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>资源 ID</th>
              <th>类型</th>
              <th>运行状态</th>
              <th>采样时间</th>
              <th>网关实例</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="o in data?.items" :key="`${o.resource_id}/${o.instance_id}/${o.observed_at}`">
              <td class="mono">{{ o.resource_id }}</td>
              <td>{{ o.resource_type === 'pool' ? '站点' : '账号' }}</td>
              <td>{{ runtimeLabels[o.status] }}</td>
              <td>{{ dateTime(o.observed_at) }}</td>
              <td>{{ o.instance_id }}</td>
            </tr>
          </tbody>
        </table>
      </div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
  </section>
</template>
