<script setup lang="ts">
import { ref } from 'vue'
import { ElDialog } from 'element-plus'
import { ChevronDown, ChevronRight, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, usePage, usePolling } from '../data'
import { useConfig, useSession } from '../stores'
import type { Pool } from '../types'
import ListState from '../components/ListState.vue'
import Pager from '../components/Pager.vue'
import ResourceState from '../components/ResourceState.vue'
import AccountList from '../components/AccountList.vue'
import PoolForm from '../components/PoolForm.vue'
const session = useSession(),
  config = useConfig()
const { data, error, loading, refresh, page, size } = usePage<Pool>('/pools')
const expanded = ref<string | null>(null),
  editing = ref<Pool | null>(null),
  open = ref(false)
usePolling(() => void refresh(true))
function edit(p?: Pool) {
  editing.value = p ?? null
  open.value = true
}
async function changed() {
  await Promise.all([refresh(true), config.refresh()])
}
function saved() {
  open.value = false
  void changed()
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
    width="min(580px, 94vw)"
    destroy-on-close
  >
    <PoolForm v-if="open" :pool="editing" @cancel="open = false" @saved="saved" />
  </ElDialog>
</template>
