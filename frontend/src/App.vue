<script setup lang="ts">
import {computed, onMounted, onUnmounted, ref} from 'vue'
import {Activity, ChartNoAxesCombined, ChevronRight, CircleUserRound, Database, FileClock, FileText, KeyRound, Layers3, LayoutDashboard, List, LogOut, Menu, RefreshCw, Shield, Users, Wallet, X} from 'lucide-vue-next'
import {ElMessage} from 'element-plus'
import {user, resume, request, signOut, message} from './api'
import AuthView from './components/AuthView.vue'
import Brand from './components/Brand.vue'
import Overview from './views/Overview.vue'
import KeysView from './views/KeysView.vue'
import ModelsView from './views/ModelsView.vue'
import RecordsView from './views/RecordsView.vue'
import UsersView from './views/UsersView.vue'
import PipelineView from './views/PipelineView.vue'
const personal = [ ['overview','账户概览',LayoutDashboard], ['keys','API Keys',KeyRound], ['models','可用模型',Layers3], ['usage','调用记录',Activity], ['settlements','消费明细',List], ['bills','历史账单',FileText], ['ledger','账户流水',Wallet] ] as const
const admin = [ ['admin-users','用户与额度',Users], ['admin-models','模型与定价',Layers3], ['admin-keys','平台密钥',KeyRound], ['admin-usage','平台调用',Activity], ['admin-settlements','平台消费',List], ['admin-ledger','平台流水',Wallet], ['admin-bills','用户账单',FileText], ['admin-overview','平台统计',ChartNoAxesCombined], ['admin-audit','操作审计',FileClock], ['admin-pipeline','采集与消息',Database] ] as const
const hash = ref(location.hash.slice(1) || 'overview'), drawer = ref(false), refresh = ref(0), loading = ref(true), initError = ref('')
const profileOpen = ref(false), profileName = ref(''), savingProfile = ref(false)
function handleHash() {hash.value = location.hash.slice(1) || 'overview'; drawer.value = false}
async function start() { loading.value = true; initError.value=''; try { await resume() } catch(e) {if(sessionStorage.length) initError.value = message(e)} finally { loading.value = false } }
onMounted(() => {window.addEventListener('hashchange',handleHash); start()})
onUnmounted(() => window.removeEventListener('hashchange',handleHash))
const current = computed(() => [...personal, ...(user.value?.role === 'ADMIN' ? admin : [])].find(n=>n[0]===hash.value) || personal[0])
const scope = computed(() => current.value[0].startsWith('admin-'))
const screen = computed(() => current.value[0].replace(/^admin-/,''))
function editProfile() {profileName.value=user.value?.displayName || '';profileOpen.value=true}
async function saveProfile() {savingProfile.value=true;try{await request('/me','PUT',{displayName:profileName.value});await resume();profileOpen.value=false;ElMessage.success('资料已更新')}catch(e){ElMessage.error(message(e))}finally{savingProfile.value=false}}
</script>
<template>
  <main class="start" v-if="loading">正在连接 Relay…</main><main class="start" v-else-if="initError"><p role="alert">{{initError}}</p><el-button @click="start">重试</el-button></main><AuthView v-else-if="!user"/>
  <div v-else class="workspace"><button v-if="drawer" class="shade" aria-label="关闭导航" @click="drawer=false"></button>
    <aside :class="{open:drawer}"><div class="side-top"><a href="#overview" aria-label="Relay 首页"><Brand/></a><button class="mobile-only icon-btn" aria-label="关闭导航" @click="drawer=false"><X/></button></div>
    <nav><h2>开发者空间</h2><a v-for="n in personal" :key="n[0]" :href="`#${n[0]}`" :class="{active:current[0]===n[0]}"><component :is="n[2]" :size="17"/>{{n[1]}}</a>
    <template v-if="user.role==='ADMIN'"><h2><Shield :size="13"/> 管理</h2><a v-for="n in admin" :key="n[0]" :href="`#${n[0]}`" :class="{active:current[0]===n[0]}"><component :is="n[2]" :size="17"/>{{n[1]}}</a></template></nav>
    <footer><button class="identity" @click="editProfile" title="编辑个人资料"><CircleUserRound :size="22"/><span>{{user.displayName || user.email}}<small>{{user.role==='ADMIN'?'管理员':'开发者'}}</small></span></button><button class="icon-btn" aria-label="退出登录" title="退出登录" @click="signOut"><LogOut :size="17"/></button></footer></aside>
    <main class="content"><header><button class="mobile-only icon-btn" aria-label="打开导航" @click="drawer=true"><Menu/></button><span>{{scope?'管理':'开发者空间'}}</span><ChevronRight :size="14"/><span>{{current[1]}}</span></header>
      <section class="page"><div class="page-head"><h1>{{current[1]}}</h1><el-button :icon="RefreshCw" @click="refresh++">刷新</el-button></div>
      <div :key="`${current[0]}-${refresh}`"><Overview v-if="screen==='overview'" :admin="scope"/><KeysView v-else-if="screen==='keys'" :admin="scope"/><ModelsView v-else-if="screen==='models'" :admin="scope"/><UsersView v-else-if="screen==='users'"/><PipelineView v-else-if="screen==='pipeline'"/><RecordsView v-else :mode="screen" :admin="scope"/></div></section></main>
    <el-dialog v-model="profileOpen" title="个人资料" width="min(420px, 93vw)"><form class="stack" @submit.prevent="saveProfile"><label>登录邮箱</label><el-input :model-value="user.email" disabled/><label>显示名称</label><el-input v-model="profileName" maxlength="80"/><el-button type="primary" native-type="submit" :loading="savingProfile">保存</el-button></form></el-dialog>
  </div>
</template>
