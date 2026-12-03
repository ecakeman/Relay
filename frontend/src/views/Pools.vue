<script setup lang="ts">
import { reactive, ref } from 'vue'
import { ElDialog, ElMessage } from 'element-plus'
import { ChevronDown, ChevronRight, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, useFormAction, usePage, usePolling } from '../data'
import { useConfig, useSession } from '../stores'
import type { Pool } from '../types'
import ListState from '../components/ListState.vue'
import Pager from '../components/Pager.vue'
import ResourceState from '../components/ResourceState.vue'
import AccountList from '../components/AccountList.vue'
const session = useSession(),
  config = useConfig()
const { data, error, loading, refresh, page, size } = usePage<Pool>('/pools')
const expanded = ref<string | null>(null),
  editing = ref<Pool | null>(null),
  open = ref(false)
const form = reactive({ name: '', base_url: '', headers: [] as Array<{ key: string; value: string }> })
const { run, saving, error: saveError } = useFormAction()
usePolling(() => void refresh(true))
function edit(p?: Pool) {
  editing.value = p ?? null
  saveError.value = ''
  Object.assign(form, {
    name: p?.name ?? '',
    base_url: p?.base_url ?? '',
    headers: Object.entries(p?.headers ?? {}).map(([key, value]) => ({ key, value })),
  })
  open.value = true
}
async function changed() {
  await Promise.all([refresh(true), config.refresh()])
}
function save() {
  void run(async () => {
    const headers: Record<string, string> = {}
    const names = new Set<string>()
    for (const h of form.headers) {
      const k = h.key.trim()
      if (!k || names.has(k.toLowerCase())) throw new Error('请求头名称不能为空或重复。')
      names.add(k.toLowerCase())
      headers[k] = h.value
    }
    const body = { name: form.name, base_url: form.base_url, headers }
    if (editing.value) await api.patch(`/pools/${editing.value.id}`, body)
    else await api.post('/pools', { ...body, enabled: true })
    open.value = false
    ElMessage.success('站点配置已保存')
    await changed()
  })
}
function toggle(p: Pool) {
  void confirmAction(`${p.enabled ? '禁用' : '启用'}站点「${p.name}」？`, async () => {
    await api.patch(`/pools/${p.id}`, { enabled: !p.enabled })
    await changed()
  })
}
function remove(p: Pool) {
  void confirmAction(`删除站点「${p.name}」？此操作会影响站点下的可路由资源。`, async () => {
    await api.remove(`/pools/${p.id}`)
    await changed()
  })
}
</script>
<template>
  <div class="page-head">
    <h1>资源池</h1>
    <div class="actions">
      <button class="icon" aria-label="刷新资源池" title="刷新" @click="changed()"><RefreshCw /></button
      ><button v-if="session.admin" class="primary" @click="edit()"><Plus />添加站点</button>
    </div>
  </div>
  <section class="section">
    <div class="section-head">
      <h2>站点与贡献账号</h2>
      <small>{{ data?.total ?? '—' }} 个站点</small>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="暂无站点"
      @retry="refresh()"
    >
      <div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>站点名称</th>
              <th>管理状态</th>
              <th>运行状态</th>
              <th>配置同步</th>
              <th v-if="session.admin">操作</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="p in data?.items" :key="p.id">
              <tr>
                <td>
                  <button
                    class="row-title"
                    :aria-expanded="expanded === p.id"
                    @click="expanded = expanded === p.id ? null : p.id"
                  >
                    <component :is="expanded === p.id ? ChevronDown : ChevronRight" />{{
                      p.name
                    }}</button
                  ><small class="under url">{{ p.base_url }}</small>
                </td>
                <td><ResourceState kind="management" :enabled="p.enabled" /></td>
                <td><ResourceState kind="runtime" :runtime="p.runtime" /></td>
                <td><ResourceState kind="sync" :version="p.config_version" /></td>
                <td v-if="session.admin">
                  <div class="actions">
                    <button
                      class="icon"
                      :aria-label="`编辑站点 ${p.name}`"
                      title="编辑站点"
                      @click="edit(p)"
                    >
                      <Pencil /></button
                    ><button @click="toggle(p)">{{ p.enabled ? '禁用' : '启用' }}</button
                    ><button
                      class="icon danger"
                      :aria-label="`删除站点 ${p.name}`"
                      title="删除站点"
                      @click="remove(p)"
                    >
                      <Trash2 />
                    </button>
                  </div>
                </td>
              </tr>
              <tr v-if="expanded === p.id">
                <td class="nested-cell" :colspan="session.admin ? 5 : 4"><AccountList :pool="p" /></td>
              </tr>
            </template>
          </tbody>
        </table></div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
  </section>
  <ElDialog
    v-model="open"
    :title="editing ? '编辑站点' : '添加站点'"
    width="min(520px, 92vw)"
    destroy-on-close
    ><form class="form-grid" @submit.prevent="save">
      <label>站点名称<input v-model.trim="form.name" required /></label
      ><label
        >上游 Base URL<input
          v-model.trim="form.base_url"
          required
          type="url"
          placeholder="https://provider.example/v1"
      /></label>
      <div class="section-head">
        <b>固定请求头</b
        ><button type="button" @click="form.headers.push({ key: '', value: '' })"><Plus />添加</button>
      </div>
      <div v-for="(h, index) in form.headers" :key="index" class="header-fields">
        <input v-model="h.key" required aria-label="请求头名称" placeholder="名称" /><input
          v-model="h.value"
          aria-label="请求头值"
          placeholder="值"
        /><button
          type="button"
          class="icon"
          aria-label="移除请求头"
          @click="form.headers.splice(index, 1)"
        >
          <Trash2 />
        </button>
      </div>
      <div v-if="saveError" class="field-error" role="alert">{{ saveError }}</div>
      <div class="form-actions">
        <button type="button" @click="open = false">取消</button
        ><button class="primary" :disabled="saving">保存站点</button>
      </div>
    </form></ElDialog
  >
</template>
