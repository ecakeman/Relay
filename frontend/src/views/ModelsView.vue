<script setup lang="ts">
import {computed, ref} from 'vue'
import {Plus} from 'lucide-vue-next'
import {ElMessage} from 'element-plus'
import {confirmAction, message, request, type Page, type Row} from '../api'
import {usePaged} from '../paging'
import DataGrid, {type Column} from '../components/DataGrid.vue'
const props=defineProps<{admin:boolean}>(), base=props.admin?'/admin/models':'/models'
const {rows,page,size,total,loading,error,load}=usePaged(base)
const dialog=ref(''), active=ref<Row>({}), history=ref<Row[]>([]), busy=ref(false)
const form=ref<Row>({})
const columns=computed<Column[]>(()=>[{key:'displayName',name:'模型'},{key:'alias',name:'调用标识',kind:'mono'},{key:'category',name:'分类'},{key:'inputPrice',name:'输入 / 千 Token',kind:'amount'},{key:'outputPrice',name:'输出 / 千 Token',kind:'amount'},...(props.admin?[{key:'enabled',name:'上架',kind:'bool' as const}]:[])])
function open(mode:string,row:Row={}) {active.value=row;form.value={alias:'',displayName:'',category:'文本',protocol:'OPENAI',description:'',enabled:true,inputPrice:'0',outputPrice:'0',...row};dialog.value=mode}
async function inspect(row:Row) {try{active.value=props.admin?row:await request(`/models/${row.id}`);history.value=props.admin?(await request<Page>(`${base}/${row.id}/prices`)).items:[];dialog.value='detail'}catch(e){ElMessage.error(message(e))}}
async function save() {
  busy.value=true
  try {
    if(dialog.value==='price') {
      await request(`${base}/${active.value.id}/prices`,'POST',{inputPrice:form.value.inputPrice,outputPrice:form.value.outputPrice})
    } else {
      const f=form.value, creating=dialog.value==='new'
      const data={alias:f.alias,displayName:f.displayName,description:f.description,category:f.category,protocol:f.protocol,enabled:f.enabled,code:f.code || undefined,...(creating?{inputPrice:f.inputPrice,outputPrice:f.outputPrice}:{})}
      await request(creating?base:`${base}/${active.value.id}`,creating?'POST':'PUT',data)
    }
    dialog.value='';await load();ElMessage.success('模型已更新')
  }
  catch(e){ElMessage.error(message(e))}finally{busy.value=false}
}
async function toggle(row:Row) {if(!(await confirmAction(`${row.enabled?'下架':'上架'} ${row.displayName}？`)))return;try{await request(`${base}/${row.id}`,'PUT',{enabled:!row.enabled});await load()}catch(e){ElMessage.error(message(e))}}
</script>
<template><div class="toolbar"><span class="units">价格单位 · Credits / 1,000 Tokens</span><el-button v-if="admin" type="primary" :icon="Plus" @click="open('new')">添加模型</el-button></div><p class="error" v-if="error" role="alert">{{error}}</p>
<DataGrid :rows="rows" :columns="columns" :loading="loading"><el-table-column label="操作" min-width="148"><template #default="{row}"><el-button link @click="inspect(row)">详情</el-button><template v-if="admin"><el-button link @click="open('edit',row)">编辑</el-button><el-button link @click="open('price',row)">定价</el-button><el-button link @click="toggle(row)">{{row.enabled?'下架':'上架'}}</el-button></template></template></el-table-column></DataGrid>
<el-pagination v-if="total>size" :current-page="page" :page-size="size" :total="total" layout="prev,pager,next,total" @current-change="load"/>
<el-dialog :model-value="!!dialog" @close="dialog=''" :title="({new:'添加模型',edit:'编辑模型',price:'发布新价格',detail:'模型详情'} as Record<string,string>)[dialog]" width="min(580px,94vw)"><template v-if="dialog==='detail'"><dl class="details"><dt>模型</dt><dd>{{active.displayName}}</dd><dt>网关标识</dt><dd>{{active.alias}}</dd><dt>说明</dt><dd>{{active.description || '—'}}</dd><dt>协议</dt><dd>{{active.protocol}}</dd></dl><template v-if="admin"><h3>价格版本</h3><DataGrid :rows="history" :columns="[{key:'effectiveAt',name:'生效时间',kind:'date'},{key:'inputPrice',name:'输入价'},{key:'outputPrice',name:'输出价'}]"/></template></template>
<form v-else class="stack" @submit.prevent="save"><template v-if="dialog!=='price'"><label>显示名称</label><el-input v-model="form.displayName" required/><label>网关模型标识</label><el-input v-model="form.alias" :disabled="dialog==='edit'" required/><label>目录标识</label><el-input v-model="form.code" placeholder="默认与网关标识相同"/><label>分类</label><el-input v-model="form.category"/><label>协议</label><el-select v-model="form.protocol"><el-option label="OpenAI Compatible" value="OPENAI"/><el-option label="Anthropic" value="ANTHROPIC"/></el-select><label>说明</label><el-input v-model="form.description" type="textarea"/></template><template v-if="dialog!=='edit'"><label>输入价格（Credits / 千 Token）</label><el-input v-model="form.inputPrice" type="number" step="0.000001" min="0" required/><label>输出价格（Credits / 千 Token）</label><el-input v-model="form.outputPrice" type="number" step="0.000001" min="0" required/></template><el-button type="primary" native-type="submit" :loading="busy">保存</el-button></form></el-dialog></template>
