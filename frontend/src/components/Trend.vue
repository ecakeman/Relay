<script setup lang="ts">
import { onMounted, onUnmounted, ref, watch } from 'vue'
import { init, use, type ECharts } from 'echarts/core'
import { LineChart } from 'echarts/charts'
import { GridComponent, TooltipComponent, AriaComponent, LegendComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import type { Usage } from '../types'
use([LineChart, GridComponent, TooltipComponent, AriaComponent, LegendComponent, CanvasRenderer])
const props = defineProps<{ rows: Usage['trend'] }>()
const host = ref<HTMLDivElement>()
let chart: ECharts | undefined
let observer: ResizeObserver | undefined
function draw() {
  chart?.setOption({
    animation: false,
    aria: { enabled: true },
    textStyle: { fontFamily: '"Noto Sans CJK SC", "Microsoft YaHei", "Noto Sans SC Variable", sans-serif' },
    color: ['#197a5c', '#849184', '#ce684c'],
    tooltip: { trigger: 'axis', renderMode: 'richText' },
    legend: { right: 4, top: 0, textStyle: { color: '#57635e' } },
    grid: { top: 42, bottom: 34, left: 48, right: 16 },
    xAxis: {
      type: 'category',
      data: props.rows.map((i) => i.day.slice(5, 10)),
      axisLine: { lineStyle: { color: '#c9d2ca' } },
    },
    yAxis: { type: 'value', minInterval: 1, splitLine: { lineStyle: { color: '#e7ece7' } } },
    series: [
      {
        name: '请求',
        type: 'line',
        data: props.rows.map((i) => i.requests),
        areaStyle: { opacity: 0.07 },
      },
      {
        name: '成功',
        type: 'line',
        data: props.rows.map((i) => i.succeeded),
        lineStyle: { type: 'dashed' },
      },
      { name: '上游报错', type: 'line', data: props.rows.map((i) => i.upstream_errors) },
    ],
  })
}
onMounted(() => {
  if (host.value) {
    chart = init(host.value)
    draw()
    void document.fonts.ready.then(draw)
    observer = new ResizeObserver(() => chart?.resize())
    observer.observe(host.value)
  }
})
watch(() => props.rows, draw)
onUnmounted(() => {
  observer?.disconnect()
  chart?.dispose()
  chart = undefined
})
</script>
<template>
  <div ref="host" class="trend" role="img" aria-label="每日请求量、成功次数与上游错误次数" />
</template>
