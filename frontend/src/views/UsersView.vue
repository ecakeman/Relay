<script setup lang="ts">
import {ref} from 'vue'
import {ElMessage} from 'element-plus'
import {confirmAction, message, request, type Row} from '../api'
import {usePaged} from '../paging'
import DataGrid from '../components/DataGrid.vue'
const {rows,total,page,size,loading,error,load}=usePaged('/admin/users')
const selected=ref<Row|null>(null), amount=ref(''), reason=ref(''), busy=ref(false)
function adjust(row:Row){selected.value=row;amount.value='';reason.value=''}
async function submit(){if(!selected.value)return;busy.value=true;try{await request(`/admin/users/${selected.value.id}/credits`,'POST',{amount:amount.value,reason:reason.value});selected.value=null;ElMessage.success('额度已调整');await load()}catch(e){ElMessage.error(message(e))}finally{busy.value=false}}
async function toggle(row:Row){if(!await confirmAction(`${row.enabled?'停用':'启用'} ${row.email}？`))return;busy.value=true;try{await request(`/admin/users/${row.id}/status`,'PUT',{enabled:!row.enabled});await load()}catch(e){ElMessage.error(message(e))}finally{busy.value=false}}
</script>
<template><p class="error" v-if="error" role="alert">{{error}}</p><DataGrid :rows="rows" :loading="loading" :columns="[{key:'id',name:'ID'},{key:'email',name:'邮箱'},{key:'displayName',name:'名称'},{key:'role',name:'角色',kind:'status'},{key:'enabled',name:'状态',kind:'bool'},{key:'balance',name:'余额 Credits',kind:'amount'},{key:'createdAt',name:'注册时间',kind:'date'}]"><el-table-column label="操作" min-width="135"><template #default="{row}"><el-button link @click="adjust(row)">调整额度</el-button><el-button link :disabled="busy" @click="toggle(row)">{{row.enabled?'停用':'启用'}}</el-button></template></el-table-column></DataGrid>
<el-pagination v-if="total>size" :current-page="page" :page-size="size" :total="total" layout="prev,pager,next,total" @current-change="load"/>
<el-dialog :model-value="!!selected" @close="selected=null" title="调整虚拟额度" width="min(460px,94vw)"><form class="stack" @submit.prevent="submit"><p>{{selected?.email}}</p><label>变动 Credits（负数表示扣减）</label><el-input v-model="amount" type="number" step="0.000001" required/><label>调整原因</label><el-input v-model="reason" required maxlength="250"/><el-button native-type="submit" type="primary" :loading="busy">记录调整</el-button></form></el-dialog></template>
