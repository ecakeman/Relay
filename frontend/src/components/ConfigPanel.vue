<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import { Radio, Send } from 'lucide-vue-next'
import { useConfig, useSession } from '../stores'
import { api } from '../api'
import { confirmAction, dateTime } from '../data'
import type { ConfigStatus } from '../types'
import type { InstanceAck } from '../types'
import ListState from './ListState.vue'
const config = useConfig(),
  session = useSession()
const applied = computed(
  () =>
    config.status?.instances.filter((i) => i.status === 'applied' && i.version >= config.status!.version)
      .length ?? 0,
)
function ackLabel(instance: InstanceAck) {
  if (instance.status === 'rejected') return '应用失败'
  return instance.version < (config.status?.version ?? 0) ? '待应用' : '已应用'
}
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
          ><span
            >已应用网关 <b>{{ applied }} / {{ config.status.instances.length }}</b></span
          >
        </div>
        <div v-if="!config.status.instances.length" class="empty-line">待应用，尚未收到网关确认。</div>
        <div v-else class="table-wrap">
          <table>
            <thead>
              <tr>
                <th>网关实例</th>
                <th>应用版本</th>
                <th>同步状态</th>
                <th>确认时间</th>
                <th>错误</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="i in config.status.instances" :key="i.instance_id">
                <td class="mono">{{ i.instance_id }}</td>
                <td>v{{ i.version }}</td>
                <td>
                  <span
                    class="badge"
                    :class="
                      i.status === 'rejected'
                        ? 'bad'
                        : i.version < config.status.version
                          ? 'warn'
                          : 'good'
                    "
                    >{{ ackLabel(i) }}</span
                  >
                </td>
                <td>{{ dateTime(i.observed_at) }}</td>
                <td>{{ i.error || '—' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </template></ListState
    >
  </section>
</template>
