<script setup lang="ts">
import { computed, watch } from 'vue'
import { ChevronLeft, ChevronRight } from 'lucide-vue-next'
import { usePage } from '../data'
import type { Filters, Named } from '../types'
const props = withDefaults(
  defineProps<{
    path: string
    label: string
    required?: boolean
    filters?: Filters
    disabled?: boolean
  }>(),
  { required: false },
)
const value = defineModel<string>({ required: true })
const { data, error, loading, page, size, refresh } = usePage<Named>(
  props.path,
  () => props.filters ?? {},
  40,
)
const selectedElsewhere = computed(
  () => value.value && !data.value?.items.some((item) => item.id === value.value),
)
watch(
  () => props.filters,
  (next, before) => {
    if (JSON.stringify(next) !== JSON.stringify(before)) value.value = ''
  },
)
</script>
<template>
  <div class="select-field">
    <select v-model="value" :aria-label="label" :required="required" :disabled="disabled">
      <option value="" :disabled="required">
        {{ loading ? '正在加载…' : required ? '请选择' : '全部' }}
      </option>
      <option v-if="selectedElsewhere" :value="value">{{ value }}</option>
      <option v-for="item in data?.items" :key="item.id" :value="item.id">{{ item.name }}</option>
    </select>
    <div v-if="data && data.total > size" class="select-pager">
      <button
        type="button"
        class="icon"
        :aria-label="`${label}选项上一页`"
        :disabled="page <= 1"
        @click="page--"
      >
        <ChevronLeft />
      </button>
      <small>{{ page }} / {{ Math.ceil(data.total / size) }}</small>
      <button
        type="button"
        class="icon"
        :aria-label="`${label}选项下一页`"
        :disabled="page * size >= data.total"
        @click="page++"
      >
        <ChevronRight />
      </button>
    </div>
    <div v-if="error" class="field-error" role="alert">
      {{ error }} <button type="button" @click="refresh()">重试</button>
    </div>
  </div>
</template>
