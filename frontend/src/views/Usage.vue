<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ElDialog } from 'element-plus'
import { Eye, Filter, ListFilter, RefreshCw, Search } from 'lucide-vue-next'
import { api, errorText } from '../api'
import { dateTime, number, protocols, sources, statuses, usePage, usePolling, useRemote } from '../data'
import type { Filters, RequestDetail, RequestRecord, Usage } from '../types'
import ListState from '../components/ListState.vue'
import Pager from '../components/Pager.vue'
import ResourceSelect from '../components/ResourceSelect.vue'
const route = useRoute()
const emptyFilters = {
  member_id: '',
  owner_id: '',
  model_id: '',
  pool_id: '',
  account_id: '',
  status: '',
  from: '',
  to: '',
}
function queryValue(k: string) {
  const v = route.query[k]
  return typeof v === 'string' ? v : ''
}
const draft = reactive({
  ...emptyFilters,
  member_id: queryValue('member_id'),
  owner_id: queryValue('owner_id'),
})
const applied = ref<Filters>({}),
  filterError = ref(''),
  lookup = ref('')
function apply() {
  if (draft.from && draft.to && Date.parse(draft.from) >= Date.parse(draft.to)) {
    filterError.value = '结束时间必须晚于开始时间。'
    return
  }
  filterError.value = ''
  const next: Filters = {}
  for (const [k, v] of Object.entries(draft))
    if (v) next[k] = k === 'from' || k === 'to' ? new Date(v).toISOString() : v
  applied.value = next
}
apply()
watch(
  () => [queryValue('member_id'), queryValue('owner_id')],
  ([member, owner]) => {
    Object.assign(draft, emptyFilters, { member_id: member, owner_id: owner })
    apply()
  },
)
const { data, error, loading, refresh, page, size } = usePage<RequestRecord>(
  '/requests',
  () => applied.value,
)
const totals = useRemote(
  () => api.get<Usage>('/usage', applied.value),
  () => [JSON.stringify(applied.value)],
)
function refreshUsage() {
  void refresh()
  void totals.refresh()
}
function resetFilters() {
  Object.assign(draft, emptyFilters)
  apply()
}
usePolling(() => {
  void refresh(true)
  void totals.refresh(true)
})
const open = ref(false),
  selected = ref<RequestDetail | null>(null),
  busy = ref(false),
  detailError = ref(''),
  detailId = ref('')
let ticket = 0
async function detail(id: string) {
  const current = ++ticket
  detailId.value = id
  selected.value = null
  detailError.value = ''
  busy.value = true
  open.value = true
  try {
    const request = await api.get<RequestDetail>(`/requests/${encodeURIComponent(id)}`)
    if (current === ticket) selected.value = request
  } catch (cause) {
    if (current === ticket) detailError.value = errorText(cause)
  } finally {
    if (current === ticket) busy.value = false
  }
}
const metadata = computed(() => {
  const r = selected.value
  if (!r) return []
  return [
    ['Relay 请求 ID', r.request_id],
    ['发起成员', r.member_name || r.member_id],
    ['Relay Key ID', r.key_id],
    ['贡献者', r.owner_name || r.owner_id],
    ['实际站点', r.pool_name || r.pool_id],
    ['实际账号', r.account_name || r.account_id],
    ['模型', r.model_name || r.model_id],
    ['协议', r.protocol ? protocols[r.protocol] : null],
    ['操作', r.operation === 'count_tokens' ? 'Token 预估' : '模型生成'],
    ['请求状态', statuses[r.status]],
    ['错误分类', r.error_class],
    ['Relay HTTP', r.http_status],
    ['上游 HTTP', r.upstream_status],
    ['上游请求 ID', r.upstream_request_id],
    ['用量来源', sources[r.usage_source]],
    ['输入 / 输出 Token', `${number(r.input_tokens)} / ${number(r.output_tokens)}`],
    ['缓存读取 / 写入', `${number(r.cache_read_tokens)} / ${number(r.cache_write_tokens)}`],
    ['耗时', r.latency_ms == null ? null : `${number(r.latency_ms)} ms`],
    ['开始时间', dateTime(r.started_at)],
    ['结束时间', dateTime(r.finished_at)],
    ['网关', r.instance_id],
  ]
})
</script>
<template>
  <div class="page-head">
    <h1>请求记录</h1>
    <button
      class="icon"
      aria-label="刷新请求"
      title="刷新请求"
      @click="refreshUsage"
    >
      <RefreshCw />
    </button>
  </div>
  <section class="section">
    <div class="section-head">
      <h2><ListFilter />筛选</h2>
    </div>
    <form class="filter-grid" @submit.prevent="apply">
      <label>发起成员<ResourceSelect v-model="draft.member_id" path="/members" label="发起成员" /></label
      ><label>贡献者<ResourceSelect v-model="draft.owner_id" path="/members" label="贡献者" /></label
      ><label>模型<ResourceSelect v-model="draft.model_id" path="/models" label="模型" /></label
      ><label>站点<ResourceSelect v-model="draft.pool_id" path="/pools" label="站点" /></label
      ><label
        >账号<ResourceSelect
          v-model="draft.account_id"
          path="/accounts"
          :filters="{ pool_id: draft.pool_id || undefined }"
          label="账号" /></label
      ><label
        >请求状态<select v-model="draft.status" aria-label="请求状态">
          <option value="">全部</option>
          <option v-for="(label, k) in statuses" :key="k" :value="k">{{ label }}</option>
        </select></label
      ><label>开始时间<input v-model="draft.from" type="datetime-local" /></label
      ><label>结束时间（不含）<input v-model="draft.to" type="datetime-local" /></label>
      <div class="actions">
        <button
          type="button"
          @click="resetFilters"
        >
          重置</button
        ><button class="primary"><Filter />应用筛选</button>
      </div>
    </form>
    <div v-if="filterError" class="field-error" role="alert">{{ filterError }}</div>
  </section>
  <section class="section">
    <div class="section-head">
      <h2>团队调用明细</h2>
      <form class="actions inline-search" @submit.prevent="detail(lookup)">
        <input
          v-model.trim="lookup"
          aria-label="按请求 ID 查看"
          placeholder="按请求 ID 查看"
          required
        /><button class="icon" aria-label="查找请求" title="查找请求"><Search /></button>
      </form>
    </div>
    <ListState :loading="totals.loading.value" :error="totals.error.value" @retry="totals.refresh()"
      ><div v-if="totals.data.value" class="footnote">
        <span>请求 {{ number(totals.data.value.requests) }}</span
        ><span>输入 {{ number(totals.data.value.input_tokens) }}</span
        ><span>输出 {{ number(totals.data.value.output_tokens) }}</span
        ><span>计量缺失 {{ number(totals.data.value.missing) }}</span>
      </div></ListState
    >
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="当前条件下暂无请求"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>开始时间 / 请求 ID</th>
              <th>成员 / 模型</th>
              <th>站点 / 账号</th>
              <th>结果</th>
              <th>输入 / 输出</th>
              <th>耗时</th>
              <th>详情</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in data?.items" :key="r.request_id">
              <td>
                {{ dateTime(r.started_at) }}<small class="under mono">{{ r.request_id }}</small>
              </td>
              <td>
                {{ r.member_name || r.member_id || '—'
                }}<small class="under">{{ r.model_name || r.model_id || '—' }}</small>
              </td>
              <td>
                {{ r.pool_name || r.pool_id || '—'
                }}<small class="under">{{ r.account_name || r.account_id || '—' }}</small>
              </td>
              <td>
                <span
                  class="badge"
                  :class="
                    r.status === 'succeeded' ? 'good' : r.status === 'upstream_error' ? 'bad' : 'warn'
                  "
                  >{{ statuses[r.status] }}</span
                ><small class="under">{{
                  r.operation === 'count_tokens' ? 'Token 预估' : '模型生成'
                }}</small>
              </td>
              <td>
                {{ number(r.input_tokens) }} / {{ number(r.output_tokens)
                }}<small class="under">{{ sources[r.usage_source] }}</small>
              </td>
              <td>{{ r.latency_ms == null ? '—' : `${number(r.latency_ms)} ms` }}</td>
              <td>
                <button
                  class="icon"
                  :aria-label="`查看请求 ${r.request_id}`"
                  title="查看详情"
                  @click="detail(r.request_id)"
                >
                  <Eye />
                </button>
              </td>
            </tr>
          </tbody>
        </table></div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
  </section>
  <ElDialog v-model="open" title="请求详情" width="min(760px, 94vw)" destroy-on-close
    ><ListState :loading="busy" :error="detailError" @retry="detail(detailId)"
      ><template v-if="selected"
        ><dl class="metadata">
          <div v-for="[label, value] in metadata" :key="String(label)">
            <dt>{{ label }}</dt>
            <dd>{{ value ?? '—' }}</dd>
          </div>
        </dl>
        <h3>上游原生信息</h3>
        <pre v-if="selected.native">{{ JSON.stringify(selected.native, null, 2) }}</pre>
        <p v-else>未取得原生信息</p></template
      ></ListState
    ></ElDialog
  >
</template>
