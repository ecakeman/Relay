<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  Activity,
  ArrowLeftRight,
  BookOpen,
  Boxes,
  Database,
  LayoutDashboard,
  LogOut,
  Menu,
  PanelLeft,
  UsersRound,
  X,
} from 'lucide-vue-next'
import { ElMessage } from 'element-plus'
import { api, errorText } from './api'
import { usePolling } from './data'
import { useConfig, useSession } from './stores'
import Auth from './components/Auth.vue'
import Brand from './components/Brand.vue'
import ListState from './components/ListState.vue'
const nav = [
  { path: '/', label: '团体总览', icon: LayoutDashboard },
  { path: '/pools', label: '资源池', icon: Database },
  { path: '/models', label: '模型目录', icon: Boxes },
  { path: '/members', label: '成员与密钥', icon: UsersRound },
  { path: '/usage', label: '请求记录', icon: ArrowLeftRight },
  { path: '/guide', label: '接入说明', icon: BookOpen },
]
const route = useRoute()
const router = useRouter()
const session = useSession()
const config = useConfig()
const mobileOpen = ref(false)
const title = computed(() => {
  if (!session.member) return route.name === 'login' ? '登录' : route.name === 'register' ? '注册' : ''
  return nav.find((item) => item.path === route.path)?.label ?? '控制台'
})
function expire() {
  ElMessage.closeAll()
  session.member = null
  config.status = null
}
async function logout() {
  try {
    await api.post('/auth/logout')
    session.starting = true
    expire()
    await router.replace('/')
  } catch (cause) {
    ElMessage.error(errorText(cause))
  } finally {
    session.starting = false
  }
}
onMounted(() => {
  window.addEventListener('relay:session-expired', expire)
  void session.restore()
})
onUnmounted(() => window.removeEventListener('relay:session-expired', expire))
watch(
  () => session.member?.id,
  (id) => {
    if (id) void config.refresh()
  },
)
watch([() => session.member?.id, () => route.meta.authPage], ([id, isAuthPage]) => {
  if (id && isAuthPage) void router.replace('/')
})
watch(
  title,
  () => {
    mobileOpen.value = false
    document.title = title.value ? `${title.value} · Relay` : 'Relay'
  },
  { immediate: true },
)
usePolling(() => {
  if (session.member) void config.refresh()
})
</script>
<template>
  <main v-if="session.starting || session.error" class="auth-screen">
    <ListState :loading="session.starting" :error="session.error" @retry="session.restore()" />
  </main>
  <Auth v-else-if="!session.member" />
  <div v-else class="shell">
    <button v-if="mobileOpen" class="scrim" aria-label="关闭导航" @click="mobileOpen = false"></button>
    <aside :class="{ open: mobileOpen }">
      <div class="aside-top">
        <Brand /><button class="mobile icon" aria-label="关闭" @click="mobileOpen = false"><X /></button>
      </div>
      <div class="workspace-label"><Activity :size="15" /> 团体资源控制台</div>
      <nav aria-label="主导航">
        <RouterLink
          v-for="item in nav"
          :key="item.path"
          :to="item.path"
          :class="{ active: route.path === item.path }"
          @click="mobileOpen = false"
          ><component :is="item.icon" />{{ item.label }}</RouterLink
        >
      </nav>
      <div class="profile">
        <span class="avatar">{{ session.member.name.slice(0, 1) }}</span>
        <div>
          <b>{{ session.member.name }}</b
          ><small>{{ session.admin ? '管理员' : '团队成员' }}</small>
        </div>
        <button class="icon" aria-label="退出登录" title="退出登录" @click="logout"><LogOut /></button>
      </div>
    </aside>
    <div class="desk">
      <header class="topbar">
        <button class="icon mobile" aria-label="打开导航" @click="mobileOpen = true"><Menu /></button
        ><PanelLeft class="desktop-only" :size="16" /><span>工作区</span><span class="crumb">/</span
        ><strong>{{ title }}</strong>
      </header>
      <main class="page"><RouterView /></main>
    </div>
  </div>
</template>
