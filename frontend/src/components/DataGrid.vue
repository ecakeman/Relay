<script setup lang="ts">
import {count, momentText, statusText, type Row} from '../api'
import { Inbox } from 'lucide-vue-next'
export interface Column { key: string; name: string; kind?: 'amount'|'date'|'status'|'mono'|'bool'; width?: number }
defineProps<{rows: Row[]; columns: Column[]; loading?: boolean; empty?: string}>()
function format(v: any, type?: string) {
  if (v == null) return '—'
  if (type === 'date') return momentText(v)
  if (type === 'amount') return count(v)
  if (type === 'status') return statusText(v)
  if (type === 'bool') return v ? '启用' : '停用'
  return String(v)
}
</script>
<template>
  <el-table :data="rows" v-loading="loading" stripe class="grid" table-layout="auto">
    <el-table-column v-for="col in columns" :key="col.key" :prop="col.key" :label="col.name" :min-width="col.width" show-overflow-tooltip>
      <template #default="{row}"><span :class="[col.kind, {muted:row[col.key]==null}]">{{format(row[col.key],col.kind)}}</span></template>
    </el-table-column>
    <slot/>
    <template #empty><div class="empty"><Inbox :size="24"/><span>{{empty || '暂无记录'}}</span></div></template>
  </el-table>
</template>
