<script setup lang="ts">
import {computed, ref} from 'vue'
import {ElMessage} from 'element-plus'
import {Search} from 'lucide-vue-next'
import {confirmAction, message, request, type Row} from '../api'
import {usePaged} from '../paging'
import DataGrid, {type Column} from '../components/DataGrid.vue'
const props=defineProps<{mode:string;admin:boolean}>()
const month=ref(''), owner=ref(''), requestId=ref(''), model=ref(''), detail=ref<Row|null>(null), busy=ref(false)
const base=`${props.admin?'/admin':''}/${props.mode}`
const filtered=['usage','settlements'].includes(props.mode)
const {rows,total,page,size,loading,error,load}=usePaged(base,()=>({month:month.value,userId:props.admin?owner.value:'',requestId:requestId.value,model:model.value}))
const fields:Record<string,Column[]>={
  usage:[{key:'startedAt',name:'开始时间',kind:'date'},{key:'model',name:'调用模型',kind:'mono'},{key:'provider',name:'供应商'},{key:'status',name:'状态',kind:'status'},{key:'usageStatus',name:'用量来源',kind:'status'},{key:'inputTokens',name:'输入',kind:'amount'},{key:'outputTokens',name:'输出',kind:'amount'},{key:'totalTokens',name:'总量',kind:'amount'}],
  settlements:[{key:'startedAt',name:'调用时间',kind:'date'},{key:'model',name:'模型',kind:'mono'},{key:'status',name:'结算状态',kind:'status'},{key:'amount',name:'消费 Credits',kind:'amount'},{key:'reason',name:'说明'}],
  bills:[{key:'month',name:'账单月份'},{key:'userId',name:'账户 ID'},{key:'requestCount',name:'结算笔数',kind:'amount'},{key:'inputTokens',name:'输入 Token',kind:'amount'},{key:'outputTokens',name:'输出 Token',kind:'amount'},{key:'amount',name:'消费 Credits',kind:'amount'}],
  ledger:[{key:'createdAt',name:'时间',kind:'date'},{key:'kind',name:'业务类型',kind:'status'},{key:'amount',name:'变动 Credits',kind:'amount'},{key:'balanceAfter',name:'变动后余额',kind:'amount'},{key:'reason',name:'原因'}],
  audit:[{key:'createdAt',name:'操作时间',kind:'date'},{key:'adminId',name:'操作人'},{key:'action',name:'操作'},{key:'targetType',name:'对象'},{key:'targetId',name:'对象标识'},{key:'detail',name:'详情'}],
}
const columns=computed<Column[]>(()=>props.admin && ['ledger','usage','settlements'].includes(props.mode)
  ? [{key:'userId',name:'用户 ID'},...fields[props.mode]] : fields[props.mode] || [])
async function replay(id:string){if(!await confirmAction('将此用量事件重新投递给计费和统计消费者？'))return;busy.value=true;try{await request(`/admin/usage/${encodeURIComponent(id)}/replay`,'POST');ElMessage.success('已请求重放');await load()}catch(e){ElMessage.error(message(e))}finally{busy.value=false}}
</script>
<template><form v-if="filtered || mode==='bills' || (admin && mode==='ledger')" class="filters" @submit.prevent="load(1)"><el-input v-if="filtered" v-model="requestId" clearable placeholder="请求 ID" aria-label="请求 ID"/><el-input v-if="filtered" v-model="model" clearable placeholder="模型" aria-label="模型"/><el-input v-if="admin" v-model="owner" clearable placeholder="用户 ID" aria-label="用户 ID"/><input v-if="mode!=='ledger'" type="month" v-model="month" aria-label="筛选月份"/><el-button :icon="Search" native-type="submit">查询</el-button></form>
<p role="alert" class="error" v-if="error">{{error}}</p><DataGrid :rows="rows" :columns="columns" :loading="loading"><el-table-column label="详情" width="110"><template #default="{row}"><el-button link @click="detail=row">查看</el-button><el-button v-if="admin && filtered" link :disabled="busy" @click="replay(row.requestId)">重放</el-button></template></el-table-column></DataGrid>
<el-pagination v-if="total>size" :current-page="page" :page-size="size" :total="total" layout="prev,pager,next,total" @current-change="load"/>
<el-drawer :model-value="!!detail" title="记录明细" size="min(580px,96vw)" @close="detail=null"><dl v-if="detail" class="details record"><template v-for="(value,key) in detail" :key="key"><dt>{{key}}</dt><dd><pre v-if="value && typeof value==='object'">{{JSON.stringify(value,null,2)}}</pre><template v-else>{{value ?? '—'}}</template></dd></template></dl></el-drawer></template>
