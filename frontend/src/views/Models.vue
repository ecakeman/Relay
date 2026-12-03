<script setup lang="ts">
import { ref } from 'vue'
import { ElDialog, ElMessage } from 'element-plus'
import { ChevronDown, ChevronRight, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, dateTime, useFormAction, usePage, usePolling } from '../data'
import { useConfig, useSession } from '../stores'
import type { Model } from '../types'
import ListState from '../components/ListState.vue'
import ModelMappings from '../components/ModelMappings.vue'
import Pager from '../components/Pager.vue'
import ResourceState from '../components/ResourceState.vue'
const session = useSession(),
  config = useConfig()
const { data, error, loading, refresh, page, size } = usePage<Model>('/models')
const expanded = ref<string | null>(null),
  editing = ref<Model | null>(null),
  open = ref(false),
  name = ref('')
const { run, saving, error: saveError } = useFormAction()
usePolling(() => void refresh(true))
function edit(model?: Model) {
  editing.value = model ?? null
  name.value = model?.name ?? ''
  saveError.value = ''
  open.value = true
}
async function changed() {
  await Promise.all([refresh(true), config.refresh()])
}
function save() {
  void run(async () => {
    if (editing.value) await api.patch(`/models/${editing.value.id}`, { name: name.value })
    else await api.post('/models', { name: name.value, enabled: true })
    open.value = false
    ElMessage.success('模型配置已保存')
    await changed()
  })
}
function toggle(m: Model) {
  void confirmAction(`${m.enabled ? '禁用' : '启用'}模型「${m.name}」？`, async () => {
    await api.patch(`/models/${m.id}`, { enabled: !m.enabled })
    await changed()
  })
}
function remove(m: Model) {
  void confirmAction(`删除统一模型「${m.name}」？`, async () => {
    await api.remove(`/models/${m.id}`)
    await changed()
  })
}
</script>
<template>
  <div class="page-head">
    <h1>模型目录</h1>
    <div class="actions">
      <button class="icon" aria-label="刷新模型" title="刷新" @click="changed()"><RefreshCw /></button
      ><button v-if="session.admin" class="primary" @click="edit()"><Plus />添加模型</button>
    </div>
  </div>
  <section class="section">
    <div class="section-head">
      <h2>统一模型</h2>
      <small>{{ data?.total ?? '—' }} 个模型</small>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="暂无模型"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>模型名称</th>
              <th>管理状态</th>
              <th>配置同步</th>
              <th>创建时间</th>
              <th v-if="session.admin">操作</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="m in data?.items" :key="m.id"
              ><tr>
                <td>
                  <button
                    class="row-title"
                    :aria-expanded="expanded === m.id"
                    @click="expanded = expanded === m.id ? null : m.id"
                  >
                    <component :is="expanded === m.id ? ChevronDown : ChevronRight" />{{ m.name }}
                  </button>
                </td>
                <td><ResourceState kind="management" :enabled="m.enabled" /></td>
                <td><ResourceState kind="sync" :version="m.config_version" /></td>
                <td>{{ dateTime(m.created_at) }}</td>
                <td v-if="session.admin">
                  <div class="actions">
                    <button
                      class="icon"
                      :aria-label="`编辑模型 ${m.name}`"
                      title="编辑模型"
                      @click="edit(m)"
                    >
                      <Pencil /></button
                    ><button @click="toggle(m)">{{ m.enabled ? '禁用' : '启用' }}</button
                    ><button
                      class="icon danger"
                      :aria-label="`删除模型 ${m.name}`"
                      title="删除模型"
                      @click="remove(m)"
                    >
                      <Trash2 />
                    </button>
                  </div>
                </td>
              </tr>
              <tr v-if="expanded === m.id">
                <td class="nested-cell" :colspan="session.admin ? 5 : 4">
                  <ModelMappings :model="m" />
                </td></tr
            ></template>
          </tbody>
        </table></div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
  </section>
  <ElDialog
    v-model="open"
    :title="editing ? '编辑模型' : '添加模型'"
    width="min(440px, 92vw)"
    destroy-on-close
    ><form class="form-grid" @submit.prevent="save">
      <label>统一模型名称<input v-model.trim="name" required /></label>
      <div v-if="saveError" class="field-error" role="alert">{{ saveError }}</div>
      <div class="form-actions">
        <button type="button" @click="open = false">取消</button
        ><button class="primary" :disabled="saving">保存模型</button>
      </div>
    </form></ElDialog
  >
</template>
