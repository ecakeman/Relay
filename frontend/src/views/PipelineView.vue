<script setup lang="ts">
import {onMounted,ref} from 'vue'
import DataGrid from '../components/DataGrid.vue'
import {count,message,momentText,request,type Row} from '../api'
const data=ref<Row>({}), error=ref(''),ready=ref(false)
onMounted(async()=>{try{data.value=await request('/admin/pipeline');ready.value=true}catch(e){error.value=message(e)}})
</script>
<template><p v-if="error" role="alert" class="error">{{error}}</p><div v-else v-loading="!ready"><div class="metrics"><div v-for="[field,label] in [['cursor','采集游标'],['pendingOutbox','待投递'],['publishedOutbox','已投递'],['pendingSettlements','待结算或核对']]" :key="field" class="metric"><span>{{label}}</span><strong>{{count(data[field])}}</strong></div></div>
<div class="section-head"><h2>Kafka 消费组</h2><small v-if="data.lastCollectionAt">最近采集 {{momentText(data.lastCollectionAt)}}</small></div><DataGrid :rows="data.groups || []" :columns="[{key:'groupId',name:'消费组',kind:'mono'},{key:'lag',name:'积压消息',kind:'amount'},{key:'error',name:'查询错误'}]"/>
<p v-if="data.lastCollectionError" class="error">{{data.lastCollectionError}}</p>
<div v-if="data.outboxErrors?.length"><div class="section-head"><h2>待重试的投递</h2></div><DataGrid :rows="data.outboxErrors" :columns="[{key:'requestId',name:'请求 ID',kind:'mono'},{key:'attempts',name:'失败次数',kind:'amount'},{key:'reason',name:'原因'},{key:'nextAttemptAt',name:'下次重试',kind:'date'}]"/></div>
<div class="section-head"><h2>消费错误</h2></div><DataGrid :rows="data.errors || []" :columns="[{key:'createdAt',name:'时间',kind:'date'},{key:'groupId',name:'消费组'},{key:'requestId',name:'请求 ID',kind:'mono'},{key:'reason',name:'错误'},{key:'recoveredAt',name:'恢复时间',kind:'date'}]" empty="没有已记录的消费错误"/></div></template>
