import { onScopeDispose, ref, shallowRef, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api, errorText } from './api'
import type { Capability, Filters, InstanceAck, Page, Protocol, RequestStatus, RuntimeStatus, Source } from './types'

export const protocols: Record<Protocol, string> = {
  chat: 'Chat Completions',
  responses: 'Responses',
  messages: 'Anthropic Messages',
}
export const capabilities: Record<Capability, string> = {
  stream: '流式',
  tools: '工具调用',
  stateful: '有状态续调',
}
export const statuses: Record<RequestStatus, string> = {
  succeeded: '成功',
  upstream_error: '上游报错',
  cancelled: '已取消',
  interrupted: '传输中断',
  rejected: '未派发',
}
export const runtimeLabels: Record<RuntimeStatus, string> = {
  healthy: '健康',
  degraded: '降级',
  cooldown: '冷却中',
  unavailable: '不可用',
  unknown: '未知',
}
export const sources: Record<Source, string> = {
  reported: '上游实报',
  estimated: '估算',
  missing: '缺失',
}
export const number = (value: number | null | undefined) =>
  value == null ? '—' : value.toLocaleString('zh-CN')
export const dateTime = (value?: string | null) =>
  value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '—'
// The platform groups samples older than five minutes under unknown in its summary.
export const stale = (value: string) => Date.now() - Date.parse(value) > 5 * 60 * 1000

export function gatewaySync(instance: InstanceAck, resourceVersion: number, desiredVersion: number):
  'applied' | 'pending' | 'failed' | 'offline' {
  if (!instance.online) return 'offline'
  if (instance.status === 'applied' && instance.version != null && instance.version >= resourceVersion)
    return 'applied'
  if (instance.status === 'rejected' && instance.version === desiredVersion) return 'failed'
  return 'pending'
}

export function useRemote<T>(load: () => Promise<T>, dependencies: () => unknown[] = () => []) {
  const data = shallowRef<T | null>(null)
  const loading = ref(true)
  const error = ref('')
  let generation = 0
  async function refresh(quiet = false) {
    const ticket = ++generation
    if (!quiet || !data.value) loading.value = true
    try {
      const result = await load()
      if (ticket === generation) {
        data.value = result
        error.value = ''
      }
    } catch (cause) {
      if (ticket === generation) error.value = errorText(cause)
    } finally {
      if (ticket === generation) loading.value = false
    }
  }
  watch(
    dependencies,
    () => {
      void refresh()
    },
    { immediate: true },
  )
  onScopeDispose(() => {
    generation++
  })
  return { data, loading, error, refresh }
}

export function usePage<T>(url: string, filters: () => Filters = () => ({}), pageSize = 12) {
  const page = ref(1)
  const size = ref(pageSize)
  watch(
    () => JSON.stringify(filters()),
    () => {
      page.value = 1
    },
    { flush: 'sync' },
  )
  const remote = useRemote<Page<T>>(
    () => api.page<T>(url, page.value, size.value, filters()),
    () => [page.value, size.value, JSON.stringify(filters())],
  )
  watch(remote.data, (result) => {
    if (result && page.value > Math.max(1, Math.ceil(result.total / size.value)))
      page.value = Math.max(1, Math.ceil(result.total / size.value))
  })
  return { ...remote, page, size }
}

export function usePolling(callback: () => void, milliseconds = 15000) {
  const timer = window.setInterval(() => {
    if (document.visibilityState === 'visible') callback()
  }, milliseconds)
  onScopeDispose(() => window.clearInterval(timer))
}

export function useFormAction() {
  const saving = ref(false)
  const error = ref('')
  async function run(action: () => Promise<void>) {
    if (saving.value) return
    error.value = ''
    saving.value = true
    try {
      await action()
    } catch (cause) {
      error.value = errorText(cause)
    } finally {
      saving.value = false
    }
  }
  return { saving, error, run }
}

export async function confirmAction(message: string, action: () => Promise<void>) {
  try {
    await ElMessageBox.confirm(message, '确认操作', {
      confirmButtonText: '确认',
      cancelButtonText: '取消',
      type: 'warning',
    })
  } catch {
    return
  }
  try {
    await action()
  } catch (cause) {
    ElMessage.error(errorText(cause))
  }
}
export async function copyValue(value: string) {
  try {
    await navigator.clipboard.writeText(value)
    ElMessage.success('已复制')
  } catch {
    ElMessage.warning('当前浏览器无法读取剪贴板权限，请手动复制。')
  }
}
