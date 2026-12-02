<script setup lang="ts">
import {computed, onMounted, ref} from 'vue'
import {Activity, ArrowUpRight, Coins, KeyRound, Timer} from 'lucide-vue-next'
import DataGrid from '../components/DataGrid.vue'
import {count, message, request, type Page, type Row} from '../api'
const props = defineProps<{admin:boolean}>()
const stats = ref<Row>({}), balance = ref<number | string | null>(null), recent = ref<Row[]>([]), error = ref(''), ready=ref(false)
onMounted(async () => {
  const base = props.admin ? '/admin' : ''
  try {
    const [s, u, a] = await Promise.all([request(`${base}/statistics`),request<Page>(`${base}/usage?size=5&page=1`),props.admin ? Promise.resolve(null) : request('/account')])
    stats.value = s; recent.value = u.items; balance.value = a?.balance ?? null; ready.value=true
  } catch(e) { error.value = message(e) }
})
const series = computed(() => (stats.value.byDay || []).slice(-14) as Row[])
const top = computed(() => Math.max(...series.value.map(r => Number(r.requestCount)),1))
</script>
<template><p v-if="error" class="error" role="alert">{{error}}</p><div v-else v-loading="!ready" class="overview">
  <div class="metrics">
    <div class="metric featured"><span><Coins :size="17"/>{{admin?'累计虚拟消费':'可用余额'}}</span><strong>{{count(admin?stats.totalCost:balance)}}</strong><small>Credits</small></div>
    <div class="metric"><span><Activity :size="17"/>模型调用</span><strong>{{count(stats.requestCount)}}</strong><small>次</small></div>
    <div class="metric"><span><KeyRound :size="17"/>Token 用量</span><strong>{{count(stats.totalTokens)}}</strong><small>Tokens</small></div>
    <div class="metric"><span><Timer :size="17"/>平均耗时</span><strong>{{count(stats.averageDurationMs)}}</strong><small>ms</small></div>
  </div><div class="split"><section><div class="section-head"><h2>每日调用</h2><small>UTC</small></div>
    <div v-if="series.length" class="chart" aria-label="每日调用量"><div v-for="p in series" :key="p.day" :title="`${p.day} · ${p.requestCount} 次`" class="bar-col"><small>{{count(p.requestCount)}}</small><div class="bar" :style="{height:`${Math.max(3,Math.round(p.requestCount/top*90))}px`}"></div><small>{{String(p.day).slice(5)}}</small></div></div><div v-else class="empty chart-empty">尚无调用数据</div>
  </section><section><div class="section-head"><h2>模型用量</h2></div><DataGrid :rows="stats.byModel || []" :columns="[{key:'model',name:'模型',kind:'mono'},{key:'requestCount',name:'请求',kind:'amount'},{key:'totalTokens',name:'Tokens',kind:'amount'}]"/></section></div>
  <div class="section-head"><h2>最近调用</h2><a :href="admin?'#admin-usage':'#usage'">查看全部 <ArrowUpRight :size="14"/></a></div>
  <DataGrid :rows="recent" :columns="[{key:'startedAt',name:'时间',kind:'date'},{key:'model',name:'模型',kind:'mono'},{key:'status',name:'状态',kind:'status'},{key:'totalTokens',name:'Tokens',kind:'amount'},{key:'durationMs',name:'耗时 (ms)',kind:'amount'}]"/>
</div></template>
