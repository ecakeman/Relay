<script setup lang="ts">
import { reactive, ref } from 'vue'
import { ElDialog, ElMessage } from 'element-plus'
import { Pencil, Plus, Trash2 } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, useFormAction, usePage, usePolling } from '../data'
import { useConfig, useSession } from '../stores'
import type { Account, Pool } from '../types'
import ListState from './ListState.vue'
import Pager from './Pager.vue'
import ResourceSelect from './ResourceSelect.vue'
import ResourceState from './ResourceState.vue'
const props = defineProps<{ pool: Pool }>()
const session = useSession(),
  config = useConfig()
const { data, error, loading, refresh, page, size } = usePage<Account>('/accounts', () => ({
  pool_id: props.pool.id,
}))
usePolling(() => void refresh(true))
const open = ref(false),
  editing = ref<Account | null>(null)
const form = reactive({ name: '', credential: '', max_concurrency: 5, owner_id: '' })
const action = useFormAction()
function edit(a?: Account) {
  editing.value = a ?? null
  action.error.value = ''
  Object.assign(form, {
    name: a?.name ?? '',
    credential: '',
    max_concurrency: a?.max_concurrency ?? 5,
    owner_id: a?.owner_id ?? '',
  })
  open.value = true
}
async function changed() {
  await Promise.all([refresh(true), config.refresh()])
}
function save() {
  void action.run(async () => {
    const body = {
      name: form.name,
      max_concurrency: form.max_concurrency,
      ...(form.credential ? { credential: form.credential } : {}),
    }
    if (editing.value) await api.patch(`/accounts/${editing.value.id}`, body)
    else
      await api.post('/accounts', {
        ...body,
        pool_id: props.pool.id,
        enabled: true,
        ...(session.admin && form.owner_id ? { owner_id: form.owner_id } : {}),
      })
    form.credential = ''
    open.value = false
    ElMessage.success('账号配置已保存')
    await changed()
  })
}
function toggle(a: Account) {
  void confirmAction(`${a.enabled ? '禁用' : '启用'}账号「${a.name}」？`, async () => {
    await api.patch(`/accounts/${a.id}`, { enabled: !a.enabled })
    await changed()
  })
}
function withdraw(a: Account) {
  void confirmAction(`撤回「${a.name}」的贡献？历史请求保留。`, async () => {
    await api.remove(`/accounts/${a.id}`)
    await changed()
  })
}
</script>
<template>
  <div class="children">
    <div class="section-head">
      <h3>{{ pool.name }} 的账号</h3>
      <button @click="edit()"><Plus />贡献账号</button>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="此站点暂无贡献账号"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>账号</th>
              <th>贡献者 ID</th>
              <th>并发占用 / 上限</th>
              <th>管理状态</th>
              <th>运行状态</th>
              <th>配置同步</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="a in data?.items" :key="a.id">
              <td>
                <b>{{ a.name }}</b>
              </td>
              <td class="mono" :title="a.owner_id">
                {{ a.owner_id === session.member?.id ? '我' : a.owner_id }}
              </td>
              <td>{{ a.runtime?.current_concurrency ?? '—' }} / {{ a.max_concurrency }}</td>
              <td><ResourceState kind="management" :enabled="a.enabled" /></td>
              <td><ResourceState kind="runtime" :runtime="a.runtime" /></td>
              <td><ResourceState kind="sync" :version="a.config_version" /></td>
              <td>
                <div v-if="session.admin || a.owner_id === session.member?.id" class="actions">
                  <button
                    class="icon"
                    :aria-label="`编辑账号 ${a.name}`"
                    title="编辑账号"
                    @click="edit(a)"
                  >
                    <Pencil /></button
                  ><button @click="toggle(a)">{{ a.enabled ? '禁用' : '启用' }}</button
                  ><button
                    class="icon danger"
                    :aria-label="`撤回账号 ${a.name}`"
                    title="撤回贡献"
                    @click="withdraw(a)"
                  >
                    <Trash2 />
                  </button>
                </div>
                <span v-else>—</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
    <ElDialog
      v-model="open"
      :title="editing ? '编辑账号' : '贡献账号'"
      width="min(480px, 92vw)"
      destroy-on-close
      @closed="form.credential = ''"
    >
      <form class="form-grid" @submit.prevent="save">
        <label>账号名称<input v-model.trim="form.name" required /></label
        ><label v-if="!editing && session.admin"
          >贡献者（默认本人）<ResourceSelect
            v-model="form.owner_id"
            path="/members"
            label="贡献者" /></label
        ><label
          >最大并发<input v-model.number="form.max_concurrency" min="1" step="1" type="number" required
        /></label>
        <label
          >{{ editing ? '替换上游凭证（选填）' : '上游凭证'
          }}<input
            v-model="form.credential"
            type="password"
            autocomplete="new-password"
            :required="!editing"
        /></label>
        <div v-if="action.error.value" class="field-error" role="alert">{{ action.error.value }}</div>
        <div class="form-actions">
          <button type="button" @click="open = false">取消</button
          ><button class="primary" :disabled="action.saving.value">保存账号</button>
        </div>
      </form>
    </ElDialog>
  </div>
</template>
