<script setup lang="ts">
import {ref} from 'vue'
import {ArrowRight, Eye, EyeOff, Network} from 'lucide-vue-next'
import Brand from './Brand.vue'
import {authenticate, message} from '../api'
const mode = ref('login'), email = ref(''), password = ref(''), show = ref(false), busy = ref(false), error = ref('')
function switchMode() { mode.value = mode.value === 'login' ? 'register' : 'login'; error.value = ''; password.value = '' }
async function submit() {
  if (busy.value) return
  busy.value = true; error.value = ''
  try { await authenticate(mode.value, email.value.trim(), password.value) } catch(e) { error.value = message(e) } finally { busy.value = false }
}
</script>
<template>
  <main class="auth"><div class="auth-shell"><Brand/><div class="auth-title"><Network :size="25"/><h1>{{ mode === 'login' ? '登录控制台' : '创建开发者账户' }}</h1></div>
    <form @submit.prevent="submit"><label for="auth-email">邮箱</label><input id="auth-email" v-model="email" required type="email" autocomplete="username" placeholder="name@example.com">
      <label for="auth-password">密码</label><div class="password"><input id="auth-password" v-model="password" required :minlength="mode === 'register' ? 8 : 1" :type="show?'text':'password'" :autocomplete="mode==='login'?'current-password':'new-password'"><button type="button" :aria-label="show?'隐藏密码':'显示密码'" @click="show=!show"><component :is="show?EyeOff:Eye" :size="17"/></button></div>
      <p v-if="error" role="alert" class="error">{{error}}</p><el-button type="primary" native-type="submit" size="large" :loading="busy">{{mode==='login'?'登录':'注册'}} <ArrowRight :size="16"/></el-button>
    </form><button class="text-btn" @click="switchMode">{{mode==='login'?'注册新账户':'返回登录'}}</button></div></main>
</template>
