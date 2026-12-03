<script setup lang="ts">
import { ref } from 'vue'
import { useRoute } from 'vue-router'
import { ElDialog, ElMessage } from 'element-plus'
import { RefreshCw } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, dateTime, useFormAction, usePage } from '../data'
import { useConfig, useSession } from '../stores'
import type { Member, SessionMember } from '../types'
import MemberKeys from '../components/MemberKeys.vue'
import InviteMember from '../components/InviteMember.vue'
import MemberContributions from '../components/MemberContributions.vue'
import ListState from '../components/ListState.vue'
import Pager from '../components/Pager.vue'
const session = useSession(),
  config = useConfig()
const tab = ref(useRoute().query.tab === 'keys' ? 'keys' : 'members')
const contributor = ref<Member | null>(null)
const showContributions = ref(false)
function contributions(member: Member) {
  contributor.value = member
  showContributions.value = true
}
const { data, error, loading, refresh, page, size } = usePage<Member>('/members')
const displayName = ref('')
const { run, saving, error: profileError } = useFormAction()
function editProfile() {
  displayName.value = session.member?.name ?? ''
  profileError.value = ''
  tab.value = 'profile'
}
function saveProfile() {
  void run(async () => {
    session.member = await api.patch<SessionMember>('/auth/me', { name: displayName.value })
    displayName.value = session.member.name
    ElMessage.success('显示名称已保存')
    await refresh(true)
  })
}
function toggle(m: Member) {
  void confirmAction(`${m.enabled ? '停用' : '启用'}成员「${m.name}」？`, async () => {
    await api.patch(`/members/${m.id}`, { enabled: !m.enabled })
    await Promise.all([refresh(true), config.refresh()])
  })
}
</script>
<template>
  <div class="page-head"><h1>成员与密钥</h1><InviteMember v-if="session.admin"/></div>
  <div class="tabs">
    <button :class="{ selected: tab === 'members' }" @click="tab = 'members'">团队成员</button
    ><button :class="{ selected: tab === 'keys' }" @click="tab = 'keys'">我的 API Key</button>
    <button :class="{ selected: tab === 'profile' }" @click="editProfile">我的资料</button>
  </div>
  <MemberKeys v-if="tab === 'keys'" />
  <section v-else-if="tab === 'profile' && session.member" class="section">
    <div class="section-head"><h2>我的资料</h2></div>
    <form class="form-grid profile-form" @submit.prevent="saveProfile">
      <label>登录邮箱<input :value="session.member.email" type="email" readonly /></label>
      <label>显示名称<input v-model.trim="displayName" maxlength="120" autocomplete="nickname" required /></label>
      <div v-if="profileError" class="field-error" role="alert">{{ profileError }}</div>
      <div><button class="primary" :disabled="saving || !displayName || displayName === session.member.name">保存名称</button></div>
    </form>
  </section>
  <section v-else class="section">
    <div class="section-head">
      <h2>团队目录</h2>
      <button class="icon" aria-label="刷新成员" title="刷新成员" @click="refresh()">
        <RefreshCw />
      </button>
    </div>
    <ListState
      :loading="loading"
      :error="error"
      :empty="!data?.items.length"
      empty-text="暂无成员"
      @retry="refresh()"
      ><div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>成员</th>
              <th>角色</th>
              <th>状态</th>
              <th>加入时间</th>
              <th>贡献账号</th>
              <th>调用明细</th>
              <th v-if="session.admin">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="m in data?.items" :key="m.id">
              <td><b>{{ m.name }}</b></td>
              <td>{{ m.role === 'admin' ? '管理员' : '成员' }}</td>
              <td>
                <span class="badge" :class="m.enabled ? 'good' : 'muted'">{{
                  m.enabled ? '已启用' : '已停用'
                }}</span>
              </td>
              <td>{{ dateTime(m.created_at) }}</td>
              <td><button @click="contributions(m)">查看账号</button></td>
              <td>
                <RouterLink :to="{ path: '/usage', query: { member_id: m.id } }">使用</RouterLink> ·
                <RouterLink :to="{ path: '/usage', query: { owner_id: m.id } }">贡献</RouterLink>
              </td>
              <td v-if="session.admin">
                <button :disabled="m.id === session.member?.id" @click="toggle(m)">
                  {{ m.enabled ? '停用' : '启用' }}
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div></ListState
    ><Pager v-if="data" v-model="page" :total="data.total" :size="size" />
  </section>
  <ElDialog v-model="showContributions" :title="`${contributor?.name ?? ''} 的贡献账号`" width="min(660px, 94vw)" destroy-on-close>
    <MemberContributions v-if="contributor" :owner-id="contributor.id"/>
  </ElDialog>
</template>
