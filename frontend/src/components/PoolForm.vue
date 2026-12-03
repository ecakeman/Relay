<script setup lang="ts">
import { onBeforeUnmount, reactive } from 'vue'
import { ElMessage } from 'element-plus'
import { Plus, Trash2, Undo2 } from 'lucide-vue-next'
import axios from 'axios'
import { api } from '../api'
import { useFormAction } from '../data'
import type { Pool } from '../types'

const props = defineProps<{ pool: Pool | null }>()
const emit = defineEmits<{ saved: []; cancel: [] }>()
const form = reactive({
  name: props.pool?.name ?? '',
  base_url: props.pool?.base_url ?? '',
  plain: Object.entries(props.pool?.headers ?? {}).map(([name, value]) => ({ name, value })),
  secrets: (props.pool?.secret_header_names ?? []).map(name => ({ name, value: '', configured: true, remove: false })),
})
const { run, saving, error } = useFormAction()
const protectedHeaders = new Set([
  'authorization', 'proxy-authorization', 'proxy-authenticate', 'api-key', 'x-api-key', 'cookie', 'set-cookie',
  'host', 'connection', 'proxy-connection', 'keep-alive', 'content-length', 'transfer-encoding', 'te', 'trailer',
  'upgrade', 'forwarded', 'via', 'content-type', 'content-encoding', 'accept-encoding', 'user-agent',
  'idempotency-key', 'x-idempotency-key',
])
const credentialName = /auth|secret|token|password|passwd|credential|apikey|accesskey|privatekey|signingkey|signature|sessionkey|key$/
const credentialWord = /(?:^|[^a-z0-9])(?:key|pwd|session)(?:[^a-z0-9]|$)/

function clearSecrets() {
  for (const header of form.secrets) header.value = ''
}
onBeforeUnmount(clearSecrets)
function removeSecret(index: number) {
  const header = form.secrets[index]
  header.value = ''
  if (header.configured) header.remove = !header.remove
  else form.secrets.splice(index, 1)
}

function headerChanges() {
  const names = new Set<string>()
  function checkName(name: string, ordinary: boolean) {
    const key = name.toLowerCase()
    if (name.length > 128 || !/^[!#$%&'*+.^_`|~\w-]+$/.test(name)) throw new Error('请输入有效的请求头名称。')
    if (protectedHeaders.has(key) || key.startsWith('x-relay-') || key.startsWith('x-forwarded-'))
      throw new Error('此请求头由网关管理，无法自定义。')
    if (ordinary && (credentialName.test(key.replace(/[^a-z0-9]/g, '')) || credentialWord.test(key)))
      throw new Error('请在敏感请求头区域设置此项。')
    if (names.has(key)) throw new Error('请求头名称重复，名称不区分大小写。')
    names.add(key)
  }
  const headers: Record<string, string> = Object.create(null)
  const secretHeaders: Record<string, string> = Object.create(null)
  const removeNames: string[] = []
  for (const h of form.plain) {
    checkName(h.name, true)
    headers[h.name] = h.value
  }
  for (const h of form.secrets) {
    if (h.remove) {
      removeNames.push(h.name)
      continue
    }
    checkName(h.name, false)
    if (h.value.trim()) secretHeaders[h.name] = h.value
    else if (!h.configured) throw new Error('请填写新增敏感请求头的值。')
  }
  return { headers, secretHeaders, removeNames }
}

function save() {
  void run(async () => {
    const { headers, secretHeaders, removeNames } = headerChanges()
    const writingSecrets = Object.keys(secretHeaders).length > 0
    const body = {
      name: form.name, base_url: form.base_url, headers,
      ...(writingSecrets ? { secret_headers: secretHeaders } : {}),
      ...(removeNames.length ? { remove_secret_headers: removeNames } : {}),
    }
    try {
      if (props.pool) await api.patch(`/pools/${props.pool.id}`, body)
      else await api.post('/pools', { ...body, enabled: true })
    } catch (cause) {
      // A failed write may echo submitted values in a server or proxy error.
      if (writingSecrets) {
        const status = axios.isAxiosError(cause) ? cause.response?.status : undefined
        throw new Error(`站点保存失败${status ? `（HTTP ${status}）` : ''}，请检查站点和请求头配置。`)
      }
      throw cause
    }
    clearSecrets()
    ElMessage.success('站点配置已保存')
    emit('saved')
  })
}
</script>

<template>
  <form class="form-grid" @submit.prevent="save">
    <label>站点名称<input v-model.trim="form.name" required /></label>
    <label>上游 Base URL<input v-model.trim="form.base_url" required type="url" placeholder="https://provider.example/v1" /></label>
    <fieldset class="header-editor">
      <legend>普通请求头</legend>
      <div v-for="(h, index) in form.plain" :key="index" class="header-fields">
        <input v-model.trim="h.name" required aria-label="普通请求头名称" placeholder="名称" spellcheck="false" />
        <input v-model="h.value" aria-label="普通请求头值" placeholder="值" />
        <button type="button" class="icon" aria-label="移除普通请求头" title="移除普通请求头" @click="form.plain.splice(index, 1)"><Trash2 /></button>
      </div>
      <button type="button" @click="form.plain.push({ name: '', value: '' })"><Plus />添加普通请求头</button>
    </fieldset>
    <fieldset class="header-editor">
      <legend>敏感请求头</legend>
      <div v-for="(h, index) in form.secrets" :key="index" class="header-fields">
        <div v-if="h.configured" class="configured-header">
          <b class="mono">{{ h.name }}</b><small>{{ h.remove ? '待删除' : '已配置' }}</small>
        </div>
        <input v-else v-model.trim="h.name" required aria-label="敏感请求头名称" placeholder="名称" spellcheck="false" />
        <input v-model="h.value" type="password" autocomplete="new-password" :disabled="h.remove" :required="!h.configured"
          :aria-label="h.configured ? `替换 ${h.name} 的值` : '敏感请求头值'" :placeholder="h.configured ? '留空保留原值' : '敏感值'" />
        <button type="button" class="icon" :aria-label="`${h.remove ? '撤销删除' : '删除敏感请求头'} ${h.name}`" :title="h.remove ? '撤销删除' : '删除敏感请求头'" @click="removeSecret(index)">
          <component :is="h.remove ? Undo2 : Trash2" />
        </button>
      </div>
      <button type="button" @click="form.secrets.push({ name: '', value: '', configured: false, remove: false })"><Plus />添加敏感请求头</button>
    </fieldset>
    <div v-if="error" class="field-error" role="alert">{{ error }}</div>
    <div class="form-actions">
      <button type="button" :disabled="saving" @click="emit('cancel')">取消</button>
      <button class="primary" :disabled="saving">保存站点</button>
    </div>
  </form>
</template>
