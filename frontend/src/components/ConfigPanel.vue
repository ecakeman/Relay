<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { Radio, Send } from 'lucide-vue-next'
import { useConfig, useSession } from '../stores'
import { api } from '../api'
import { confirmAction, dateTime, gatewaySync } from '../data'
import type { ConfigStatus } from '../types'
import ListState from './ListState.vue'
const config = useConfig(),
  session = useSession()
const states = {
  applied: { label: '在线 · 已应用', tone: 'good' },
  pending: { label: '在线 · 待应用', tone: 'warn' },
  failed: { label: '在线 · 应用失败', tone: 'bad' },
  offline: { label: '离线', tone: 'muted' },
}
const instances = computed(() => {
  const status = config.status
  if (!status) return []
  return status.instances.map(instance => ({
    ...instance, sync: gatewaySync(instance, status.version, status.version),
  }))
})
const online = computed(() => instances.value.filter(instance => instance.online))
const applied = computed(() => online.value.filter(instance => instance.sync === 'applied').length)
function publish() {
  void confirmAction('将当前资源配置作为新版本重新发布到网关？', async () => {
    config.status = await api.post<ConfigStatus>('/config/republish')
    await config.refresh()
    ElMessage.success('已提交配置发布')
  })
}
</script>
<template>
  <section class="section">
    <div class="section-head">
      <div>
        <h2><Radio />网关配置</h2>
      </div>
      <button v-if="session.admin" @click="publish"><Send />重新发布</button>
    </div>
    <ListState :loading="config.busy && !config.status" :error="config.error" @retry="config.refresh()"
      ><template v-if="config.status">
        <div class="config-strip">
          <span
            >数据库已保存 <b>v{{ config.status.version }}</b></span
          ><span
            >Kafka 已发布 <b>v{{ config.status.published_version }}</b></span
          ><span v-if="online.length">在线网关已应用 <b>{{ applied }} / {{ online.length }}</b></span>
          <span v-else>无在线网关</span>
        </div>
        <div v-if="!instances.length" class="empty-line">尚未收到网关心跳。</div>
        <div v-else class="table-wrap">
          <table>
            <thead>
              <tr>
                <th>网关实例 / 启动 ID</th>
                <th>同步状态</th>
                <th>最近心跳</th>
                <th>心跳版本 / 期望版本</th>
                <th>配置 ACK</th>
                <th>ACK 时间</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="i in instances" :key="i.instance_id">
                <td class="mono">{{ i.instance_id }}<small class="under mono">{{ i.boot_id ?? '—' }}</small></td>
                <td><span class="badge" :class="states[i.sync].tone">{{ states[i.sync].label }}</span></td>
                <td>{{ dateTime(i.last_seen_at) }}</td>
                <td>{{ i.config_version == null ? '—' : `v${i.config_version}` }} / v{{ config.status.version }}</td>
                <td>
                  {{ i.status && i.version != null ? `v${i.version} · ${i.status === 'applied' ? '已应用' : '应用失败'}` : '尚无确认' }}
                  <small v-if="i.error" class="under">{{ i.error }}</small>
                </td>
                <td>{{ dateTime(i.observed_at) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </template></ListState
    >
  </section>
</template>
