<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowLeft, LogIn, UserPlus } from 'lucide-vue-next'
import { api } from '../api'
import { useFormAction } from '../data'
import { useSession } from '../stores'
import type { LoginInput, RegistrationInput, SessionMember } from '../types'

const route = useRoute()
const router = useRouter()
const session = useSession()
const mode = computed(() => route.name === 'login' || route.name === 'register' ? route.name : null)
const email = ref('')
const password = ref('')
const invitation = ref('')
const name = ref('')
const { saving, error, run } = useFormAction()

watch(mode, () => {
  error.value = ''
  password.value = ''
  invitation.value = ''
  name.value = ''
})

function enter(name: 'login' | 'register') {
  void router.push({ name, query: route.fullPath === '/' ? {} : { next: route.fullPath } })
}

function destination() {
  const next = route.query.next
  if (typeof next !== 'string' || !next.startsWith('/') || next.startsWith('//') || next.includes('\\')) return '/'
  const target = router.resolve(next)
  return target.name && !target.meta.authPage ? target.fullPath : '/'
}

function submit() {
  void run(async () => {
    const login: LoginInput = { email: email.value, password: password.value }
    const body: LoginInput | RegistrationInput = mode.value === 'register'
      ? { ...login, invite_code: invitation.value, ...(name.value ? { name: name.value } : {}) }
      : login
    const result = await api.post<SessionMember>(`/auth/${mode.value}`, body)
    password.value = ''
    invitation.value = ''
    await router.replace(destination())
    session.member = result
  })
}
</script>

<template>
  <div class="auth-screen">
    <main v-if="!mode" class="auth-entry" aria-label="账号入口">
      <button type="button" class="primary" @click="enter('login')"><LogIn/>登录</button>
      <button type="button" @click="enter('register')"><UserPlus/>注册</button>
    </main>
    <main v-else class="auth-sheet">
      <div class="auth-title">
        <button class="icon" type="button" title="返回" aria-label="返回" :disabled="saving" @click="router.push(destination())"><ArrowLeft/></button>
        <h1>{{ mode === 'login' ? '登录' : '注册' }}</h1>
      </div>
      <form class="form-grid" @submit.prevent="submit">
        <label>邮箱<input v-model.trim="email" type="email" required autocomplete="username"/></label>
        <label>密码<input
          v-model="password" type="password" required
          :minlength="mode === 'register' ? 8 : undefined"
          :maxlength="mode === 'register' ? 256 : undefined"
          :autocomplete="mode === 'login' ? 'current-password' : 'new-password'"
        /></label>
        <label v-if="mode === 'register'">邀请码<input v-model.trim="invitation" required autocomplete="off" autocapitalize="none" spellcheck="false"/></label>
        <label v-if="mode === 'register'">显示名称（选填）<input v-model.trim="name" maxlength="120" autocomplete="nickname" placeholder="默认使用邮箱 @ 前的部分"/></label>
        <div v-if="error" class="field-error" role="alert">{{ error }}</div>
        <button class="primary" :disabled="saving">{{ saving ? '正在提交…' : mode === 'login' ? '登录' : '注册' }}</button>
      </form>
    </main>
  </div>
</template>
