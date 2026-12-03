<script setup lang="ts">
import { ref } from 'vue'
import { ElDialog } from 'element-plus'
import { Ban, Copy, KeyRound, Plus } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, copyValue, dateTime, useFormAction, usePage } from '../data'
import { useConfig } from '../stores'
import type { CreatedKey, Key } from '../types'
import ListState from './ListState.vue'
import Pager from './Pager.vue'
const { data, error, loading, refresh, page, size } = usePage<Key>('/keys')
const config = useConfig()
const open = ref(false),
  name = ref(''),
  token = ref(''),
  revealed = ref(false)
const { run, saving, error: saveError } = useFormAction()
function beginCreate() {
  name.value = ''
  saveError.value = ''
  open.value = true
}
function create() {
  void run(async () => {
    const result = await api.post<CreatedKey>('/keys', { name: name.value })
    token.value = result.token
    open.value = false
    revealed.value = true
    await Promise.all([refresh(true), config.refresh()])
  })
}
function revoke(key: Key) {
  void confirmAction(`撤销密钥「${key.name}」？使用此密钥的客户端需要更换密钥。`, async () => {
    await api.remove(`/keys/${key.id}`)
    await Promise.all([refresh(true), config.refresh()])
  })
}
</script>
<template>
  <section class="section">
    <div class="section-head">
      <h2><KeyRound />我的 Relay API Key</h2>
      <button
        class="primary"
        @click="beginCreate"
      >
        <Plus />创建密钥
      </button>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="尚未创建 Relay API Key"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>名称</th>
              <th>密钥前缀</th>
              <th>状态</th>
              <th>创建时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="k in data?.items" :key="k.id">
              <td>
                <b>{{ k.name }}</b>
              </td>
              <td class="mono">{{ k.prefix }}••••</td>
              <td>
                <span class="badge" :class="k.enabled ? 'good' : 'muted'">{{
                  k.enabled ? '有效' : '已撤销'
                }}</span>
              </td>
              <td>{{ dateTime(k.created_at) }}</td>
              <td>
                <button
                  v-if="k.enabled"
                  :aria-label="`撤销密钥 ${k.name}`"
                  title="撤销密钥"
                  class="icon danger"
                  @click="revoke(k)"
                >
                  <Ban />
                </button>
              </td>
            </tr>
          </tbody>
        </table></div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
  </section>
  <ElDialog v-model="open" title="创建 Relay API Key" width="min(460px, 92vw)" destroy-on-close
    ><form class="form-grid" @submit.prevent="create">
      <label>密钥名称<input v-model.trim="name" required placeholder="例如：工作电脑" /></label>
      <div v-if="saveError" class="field-error" role="alert">{{ saveError }}</div>
      <div class="form-actions">
        <button type="button" @click="open = false">取消</button
        ><button class="primary" :disabled="saving">创建</button>
      </div>
    </form></ElDialog
  >
  <ElDialog
    v-model="revealed"
    title="密钥已创建"
    width="min(500px, 92vw)"
    :close-on-click-modal="false"
    destroy-on-close
    @closed="token = ''"
    ><p>完整密钥仅在此处显示一次，请保存到客户端。</p>
    <div class="secret">
      <code>{{ token }}</code
      ><button class="icon" aria-label="复制密钥" title="复制密钥" @click="copyValue(token)">
        <Copy />
      </button>
    </div>
    <div class="form-actions">
      <button class="primary" @click="revealed = false">已保存</button>
    </div></ElDialog
  >
</template>
