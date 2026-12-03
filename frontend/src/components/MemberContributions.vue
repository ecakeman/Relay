<script setup lang="ts">
import { usePage } from '../data'
import type { Account } from '../types'
import ListState from './ListState.vue'
import Pager from './Pager.vue'
import ResourceState from './ResourceState.vue'

const props = defineProps<{ ownerId: string }>()
const { data, loading, error, refresh, page, size } = usePage<Account>('/accounts', () => ({
  owner_id: props.ownerId,
}))
</script>

<template>
  <ListState
    :loading="loading"
    :error="error"
    :empty="!data?.items.length"
    empty-text="该成员当前没有贡献账号"
    @retry="refresh()"
  >
    <div class="table-wrap">
      <table>
        <thead>
          <tr>
            <th>账号</th>
            <th>所属站点 ID</th>
            <th>并发上限</th>
            <th>管理状态</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="account in data?.items" :key="account.id">
            <td>{{ account.name }}</td>
            <td class="mono">{{ account.pool_id }}</td>
            <td>{{ account.max_concurrency }}</td>
            <td><ResourceState kind="management" :enabled="account.enabled" /></td>
          </tr>
        </tbody>
      </table>
    </div>
  </ListState>
  <Pager v-if="data" v-model="page" :total="data.total" :size="size" />
</template>
