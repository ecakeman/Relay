<script setup lang="ts">
import {ref} from 'vue'
import {ElMessage} from 'element-plus'
import {Copy, Plus} from 'lucide-vue-next'
import {confirmAction, copy, count, message, request, type Row} from '../api'
import {usePaged} from '../paging'
import DataGrid, {type Column} from '../components/DataGrid.vue'
const props = defineProps<{admin:boolean}>()
const base = props.admin?'/admin/keys':'/keys', owner=ref('')
const {rows,total,page,size,loading,error,load}=usePaged(base,()=>({userId:props.admin?owner.value:''}))
const cols: Column[]=[{key:'name',name:'名称'},{key:'prefix',name:'密钥标识',kind:'mono'},{key:'projectId',name:'项目'},{key:'enabled',name:'状态',kind:'bool'},{key:'createdAt',name:'创建时间',kind:'date'}]
if(props.admin) cols.unshift({key:'userId',name:'用户 ID'})
const creating=ref(false), dialog=ref(false), secret=ref(''), busy=ref(false), name=ref(''), project=ref('default'), target=ref(''), detail=ref<Row|null>(null)
function begin() {name.value='';project.value='default';target.value=owner.value;creating.value=true}
function reveal(value: string) {secret.value=value;dialog.value=true}
async function create() {busy.value=true;try{const path=props.admin?`/admin/users/${encodeURIComponent(target.value)}/keys`:'/keys'; const key=await request(path,'POST',{name:name.value,projectId:project.value});creating.value=false;reveal(key.secret);await load(1)}catch(e){ElMessage.error(message(e))}finally{busy.value=false}}
async function change(row:Row,action:'disable'|'rotate'|'delete') {
  const title=action==='rotate'?'轮换后原密钥将失效。':action==='disable'?'停用后使用此密钥的调用将被拒绝。':'撤销此密钥？历史记录将保留。'
  if(!(await confirmAction(title))) return
  busy.value=true
  try {const result=await request(`${base}/${row.id}${action==='delete'?'':'/'+action}`,action==='delete'?'DELETE':'POST'); if(action==='rotate') reveal(result.secret); else ElMessage.success('密钥状态已更新');await load()}
  catch(e){ElMessage.error(message(e))}finally{busy.value=false}
}
async function stats(row: Row) {try{detail.value=await request(`/keys/${row.id}/statistics`)}catch(e){ElMessage.error(message(e))}}
</script>
<template><div class="toolbar"><form v-if="admin" @submit.prevent="load(1)"><el-input v-model="owner" placeholder="用户 ID" clearable aria-label="用户 ID"/><el-button native-type="submit">筛选</el-button></form><el-button type="primary" :icon="Plus" @click="begin">创建密钥</el-button></div><p class="error" v-if="error" role="alert">{{error}}</p>
<DataGrid :rows="rows" :columns="cols" :loading="loading" empty="还没有 API Key"><el-table-column label="网关同步" min-width="85"><template #default="{row}">{{row.synced?'已同步':'待同步'}}</template></el-table-column><el-table-column label="操作" min-width="215"><template #default="{row}"><el-button v-if="!admin" link @click="stats(row)">用量</el-button><el-button link :disabled="busy || !row.enabled" @click="change(row,'rotate')">轮换</el-button><el-button link :disabled="busy || !row.enabled" @click="change(row,'disable')">停用</el-button><el-button link type="danger" :disabled="busy" @click="change(row,'delete')">撤销</el-button></template></el-table-column></DataGrid>
<el-pagination v-if="total>size" :current-page="page" :page-size="size" :total="total" layout="prev,pager,next,total" @current-change="load"/>
<el-dialog v-model="creating" title="创建 API Key" width="min(450px,94vw)"><form class="stack" @submit.prevent="create"><template v-if="admin"><label>用户 ID</label><el-input v-model="target" required pattern="[0-9]+"/></template><label>密钥名称</label><el-input v-model="name" required maxlength="70" placeholder="例如 本地开发"/><label>项目标识</label><el-input v-model="project" required maxlength="64"/><el-button type="primary" native-type="submit" :loading="busy">创建密钥</el-button></form></el-dialog>
<el-dialog v-model="dialog" title="新密钥" width="min(490px,94vw)" @closed="secret=''" :close-on-click-modal="false"><p>完整密钥仅在此处显示一次。</p><code class="secret">{{secret}}</code><el-button type="primary" :icon="Copy" @click="copy(secret)">复制密钥</el-button></el-dialog>
<el-dialog :model-value="!!detail" @close="detail=null" title="密钥用量" width="min(430px,94vw)"><dl v-if="detail" class="details"><dt>请求次数</dt><dd>{{count(detail.requestCount)}}</dd><dt>总 Token</dt><dd>{{count(detail.totalTokens)}}</dd><dt>虚拟消费</dt><dd>{{count(detail.totalCost)}} Credits</dd></dl></el-dialog></template>
