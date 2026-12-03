<script setup lang="ts">
import { ref } from 'vue'
import { useRoute } from 'vue-router'
import { ElDialog } from 'element-plus'
import { RefreshCw } from 'lucide-vue-next'
import { api } from '../api'
import { confirmAction, dateTime, usePage } from '../data'
import { useConfig, useSession } from '../stores'
import type { Member } from '../types'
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
  </div>
  <MemberKeys v-if="tab === 'keys'" />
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
              <td>
                <b>{{ m.name }}</b
                ><small class="under">{{ m.email }}</small>
              </td>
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
