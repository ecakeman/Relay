<script setup lang="ts">
import { ref } from 'vue'
import { ElDialog, ElMessage } from 'element-plus'
import { Copy, TicketPlus } from 'lucide-vue-next'
import { api, errorText } from '../api'
import { copyValue } from '../data'
import type { CreatedInvitation } from '../types'

const saving = ref(false)
const open = ref(false)
const code = ref('')

async function generate() {
  if (saving.value) return
  saving.value = true
  try {
    const invitation = await api.post<CreatedInvitation>('/invitations', {})
    code.value = invitation.code
    open.value = true
  } catch (error) {
    ElMessage.error(errorText(error))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <button class="primary" :disabled="saving" @click="generate"><TicketPlus/>{{ saving ? '正在生成…' : '生成邀请码' }}</button>
  <ElDialog v-model="open" title="一次性邀请码" width="min(480px, 92vw)" destroy-on-close @closed="code = ''">
    <div class="secret"><code>{{ code }}</code><button class="icon" title="复制邀请码" aria-label="复制邀请码" @click="copyValue(code)"><Copy/></button></div>
    <div class="form-actions"><button class="primary" @click="open = false">完成</button></div>
  </ElDialog>
</template>
