<script setup lang="ts">
import {onMounted, ref} from 'vue'
import DataGrid from '../components/DataGrid.vue'
import {count, message, momentText, request} from '../api'

interface QueueState {
  queue: string
  ready: number | null
  deadLetterQueue: string
  deadLetterReady: number | null
  lastSuccessAt: string | null
  error: string | null
}
interface ConsumerError {
  queue: string; requestId: string | null; reason: string; attempts: number
  createdAt: string; recoveredAt: string | null
}
interface PublishError { requestId: string; attempts: number; reason: string; nextAttemptAt: string }
interface Pipeline {
  cursor: number; lastCollectionAt: string | null; lastCollectionError: string | null
  pendingOutbox: number; failedOutbox: number; publishedOutbox: number
  pendingSettlements: number; quarantinedRecords: number; failedMessages: number
  queues: QueueState[]; errors: ConsumerError[]; outboxErrors: PublishError[]
}
const metrics = [
  ['cursor', '采集游标'], ['pendingOutbox', '待投递'], ['failedOutbox', '投递失败待重试'],
  ['pendingSettlements', '待结算或核对'], ['quarantinedRecords', '隔离记录'], ['failedMessages', '未恢复的消费错误']
] as const
const data = ref<Pipeline>()
const error = ref('')
onMounted(async () => {
  try { data.value = await request<Pipeline>('/admin/pipeline') }
  catch (cause) { error.value = message(cause) }
})
</script>

<template>
  <p v-if="error" role="alert" class="error">{{ error }}</p>
  <div v-else-if="data">
    <div class="metrics">
      <div v-for="[field, label] in metrics" :key="field" class="metric">
        <span>{{ label }}</span><strong>{{ count(data[field]) }}</strong>
      </div>
    </div>
    <div class="section-head"><h2>RabbitMQ 消费队列</h2><small v-if="data.lastCollectionAt">最近采集 {{ momentText(data.lastCollectionAt) }}</small></div>
    <p v-if="data.lastCollectionError" class="error">{{ data.lastCollectionError }}</p>
    <DataGrid :rows="data.queues" :columns="[
      {key:'queue',name:'队列',kind:'mono'}, {key:'ready',name:'等待领取',kind:'amount'},
      {key:'deadLetterReady',name:'死信待查',kind:'amount'}, {key:'lastSuccessAt',name:'最近处理成功',kind:'date'},
      {key:'error',name:'查询错误'}]"/>
    <template v-if="data.outboxErrors.length">
      <div class="section-head"><h2>待重试的投递</h2></div>
      <DataGrid :rows="data.outboxErrors" :columns="[{key:'requestId',name:'请求 ID',kind:'mono'},{key:'attempts',name:'尝试次数',kind:'amount'},{key:'reason',name:'原因'},{key:'nextAttemptAt',name:'下次重试',kind:'date'}]"/>
    </template>
    <div class="section-head"><h2>消费错误</h2></div>
    <DataGrid :rows="data.errors" :columns="[{key:'createdAt',name:'时间',kind:'date'},{key:'queue',name:'队列'},{key:'requestId',name:'请求 ID',kind:'mono'},{key:'reason',name:'错误'},{key:'attempts',name:'尝试次数'},{key:'recoveredAt',name:'恢复时间',kind:'date'}]" empty="没有已记录的消费错误"/>
  </div>
  <p v-else class="muted" role="status">正在读取管线状态…</p>
</template>
