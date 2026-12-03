<script setup lang="ts">
import { reactive, ref } from 'vue'
import { ElDialog, ElMessage } from 'element-plus'
import { Pencil, Plus, Trash2 } from 'lucide-vue-next'
import { api } from '../api'
import { capabilities, confirmAction, protocols, useFormAction, usePage, usePolling } from '../data'
import { useConfig, useSession } from '../stores'
import type { Capability, Mapping, Model, Protocol } from '../types'
import ListState from './ListState.vue'
import Pager from './Pager.vue'
import ResourceState from './ResourceState.vue'
import ResourceSelect from './ResourceSelect.vue'
const props = defineProps<{ model: Model }>()
const emit = defineEmits<{ changed: [] }>()
const session = useSession(),
  config = useConfig()
const { data, error, loading, refresh, page, size } = usePage<Mapping>('/mappings', () => ({
  model_id: props.model.id,
}))
usePolling(() => void refresh(true))
const editing = ref<Mapping | null>(null),
  open = ref(false)
const form = reactive<{
  pool_id: string
  protocol: Protocol
  upstream_model: string
  capabilities: Capability[]
}>({ pool_id: '', protocol: 'responses', upstream_model: '', capabilities: [] })
const { run, saving, error: saveError } = useFormAction()
function edit(m?: Mapping) {
  editing.value = m ?? null
  saveError.value = ''
  Object.assign(form, {
    pool_id: m?.pool_id ?? '',
    protocol: m?.protocol ?? 'responses',
    upstream_model: m?.upstream_model ?? '',
    capabilities: [...(m?.capabilities ?? [])],
  })
  open.value = true
}
async function changed() {
  emit('changed')
  await Promise.all([refresh(true), config.refresh()])
}
function save() {
  void run(async () => {
    const fields = { ...form, model_id: props.model.id }
    if (editing.value) await api.patch(`/mappings/${editing.value.id}`, fields)
    else await api.post('/mappings', { ...fields, enabled: true })
    open.value = false
    ElMessage.success('模型映射已保存')
    await changed()
  })
}
function toggle(m: Mapping) {
  void confirmAction(`${m.enabled ? '禁用' : '启用'}映射「${m.upstream_model}」？`, async () => {
    await api.patch(`/mappings/${m.id}`, { enabled: !m.enabled })
    await changed()
  })
}
function remove(m: Mapping) {
  void confirmAction(`删除上游映射「${m.upstream_model}」？`, async () => {
    await api.remove(`/mappings/${m.id}`)
    await changed()
  })
}
</script>
<template>
  <div class="children">
    <div class="section-head">
      <h3>上游映射</h3>
      <button v-if="session.admin" @click="edit()"><Plus />添加映射</button>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="此模型暂无上游映射"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>上游模型 / 站点 ID</th>
              <th>协议与能力</th>
              <th>管理状态</th>
              <th>配置同步</th>
              <th v-if="session.admin">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="m in data?.items" :key="m.id">
              <td>
                <b>{{ m.upstream_model }}</b
                ><small class="under mono">{{ m.pool_id }}</small>
              </td>
              <td>
                {{ protocols[m.protocol]
                }}<small class="under">{{
                  m.capabilities.map((c) => capabilities[c]).join(' · ') || '基础生成'
                }}</small>
              </td>
              <td><ResourceState kind="management" :enabled="m.enabled" /></td>
              <td><ResourceState kind="sync" :version="m.config_version" /></td>
              <td v-if="session.admin">
                <div class="actions">
                  <button
                    class="icon"
                    :aria-label="`编辑映射 ${m.upstream_model}`"
                    title="编辑映射"
                    @click="edit(m)"
                  >
                    <Pencil /></button
                  ><button @click="toggle(m)">{{ m.enabled ? '禁用' : '启用' }}</button
                  ><button
                    class="icon danger"
                    :aria-label="`删除映射 ${m.upstream_model}`"
                    title="删除映射"
                    @click="remove(m)"
                  >
                    <Trash2 />
                  </button>
                </div>
              </td>
            </tr>
          </tbody>
        </table></div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
    <ElDialog
      v-model="open"
      :title="editing ? '编辑映射' : '添加映射'"
      width="min(490px, 92vw)"
      destroy-on-close
      ><form class="form-grid" @submit.prevent="save">
        <label
          >所属站点<ResourceSelect
            v-model="form.pool_id"
            path="/pools"
            required
            label="所属站点" /></label
        ><label>上游模型名称<input v-model.trim="form.upstream_model" required /></label
        ><label
          >入口协议<select v-model="form.protocol">
            <option v-for="(name, value) in protocols" :key="value" :value="value">{{ name }}</option>
          </select></label
        >
        <fieldset>
          <legend>已验证能力</legend>
          <label v-for="(name, c) in capabilities" :key="c" class="check"
            ><input v-model="form.capabilities" type="checkbox" :value="c" />{{ name }}</label
          >
        </fieldset>
        <div v-if="saveError" class="field-error" role="alert">{{ saveError }}</div>
        <div class="form-actions">
          <button type="button" @click="open = false">取消</button
          ><button class="primary" :disabled="saving">保存映射</button>
        </div>
      </form></ElDialog
    >
  </div>
</template>
