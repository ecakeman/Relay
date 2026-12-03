<script setup lang="ts">
import { ChevronLeft, ChevronRight } from 'lucide-vue-next'
defineProps<{ total: number; size: number }>()
const page = defineModel<number>({ required: true })
</script>
<template>
  <div class="pager">
    <span>共 {{ total.toLocaleString() }} 条</span>
    <div class="actions">
      <button class="icon" aria-label="上一页" :disabled="page <= 1" @click="page--">
        <ChevronLeft />
      </button>
      <span>{{ page }} / {{ Math.max(1, Math.ceil(total / size)) }}</span>
      <button class="icon" aria-label="下一页" :disabled="page * size >= total" @click="page++">
        <ChevronRight />
      </button>
    </div>
  </div>
</template>
