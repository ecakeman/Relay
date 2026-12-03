<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { ArrowRight } from 'lucide-vue-next'
import { api } from '../api'
import { useFormAction } from '../data'
import { useSession } from '../stores'
import type { Member } from '../types'
import Brand from './Brand.vue'
import ResourceSelect from './ResourceSelect.vue'
const session = useSession()
const mode = ref<'login' | 'register'>('login')
const form = reactive({
  email: '',
  password: '',
  name: '',
  pool_id: '',
  account_name: '',
  credential: '',
  max_concurrency: 5,
})
const { saving, error, run } = useFormAction()
watch(mode, () => {
  error.value = ''
  form.password = ''
  form.credential = ''
})
function submit() {
  void run(async () => {
    const payload = mode.value === 'login' ? { email: form.email, password: form.password } : { ...form }
    session.member = await api.post<Member>(`/auth/${mode.value}`, payload)
    form.password = ''
    form.credential = ''
  })
}
</script>
<template>
  <div class="auth-screen">
    <main class="auth-sheet">
      <Brand />
      <h1>{{ mode === 'login' ? '登录资源控制台' : '加入团队' }}</h1>
      <div class="tabs">
        <button :class="{ selected: mode === 'login' }" @click="mode = 'login'">登录</button
        ><button :class="{ selected: mode === 'register' }" @click="mode = 'register'">
          贡献账号加入
        </button>
      </div>
      <form class="form-grid" @submit.prevent="submit">
        <label v-if="mode === 'register'"
          >成员名称<input v-model.trim="form.name" required maxlength="120" autocomplete="name"
        /></label>
        <label
          >邮箱<input v-model.trim="form.email" required type="email" autocomplete="username"
        /></label>
        <label
          >密码<input
            v-model="form.password"
            required
            type="password"
            :autocomplete="mode === 'login' ? 'current-password' : 'new-password'"
        /></label>
        <template v-if="mode === 'register'"
          ><h3>首个贡献账号</h3>
          <label
            >所属站点<ResourceSelect
              v-model="form.pool_id"
              path="/public/pools"
              label="所属站点"
              required
          /></label>
          <div class="field-pair">
            <label>账号名称<input v-model.trim="form.account_name" required /></label
            ><label
              >最大并发<input
                v-model.number="form.max_concurrency"
                type="number"
                required
                min="1"
                step="1"
            /></label>
          </div>
          <label
            >上游凭证<input
              v-model="form.credential"
              required
              type="password"
              autocomplete="new-password"
          /></label>
        </template>
        <div v-if="error" class="field-error" role="alert">{{ error }}</div>
        <button class="primary" :disabled="saving">
          {{ saving ? '正在提交…' : mode === 'login' ? '登录' : '贡献并加入' }}<ArrowRight />
        </button>
      </form>
    </main>
  </div>
</template>
