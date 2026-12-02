import { ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'

export type Row = Record<string, any>
export interface Page { items: Row[]; total: number }
export interface User { id: number; email: string; role: string; displayName?: string; enabled: boolean }
export const user = ref<User | null>(null)
const tokenName = 'relay.platform.session'

function clearSession() {
  sessionStorage.removeItem(tokenName)
  user.value = null
  location.hash = ''
}

export async function signOut() {
  try {
    await request('/auth/logout', 'POST')
  } catch (error) {
    if (user.value) ElMessage.warning(`退出服务端会话失败：${message(error)}`)
  } finally {
    clearSession()
  }
}

export async function request<T = Row>(path: string, method = 'GET', data?: unknown): Promise<T> {
  const token = sessionStorage.getItem(tokenName)
  const headers: Record<string, string> = {Accept: 'application/json'}
  if (token) headers.Authorization = `Bearer ${token}`
  if (data !== undefined) headers['Content-Type'] = 'application/json'
  const response = await fetch(`/api${path}`, {method, headers, body: data === undefined ? undefined : JSON.stringify(data), cache: 'no-store'})
  const text = await response.text()
  let json: any = null
  try { json = text ? JSON.parse(text) : null } catch { /* The reverse proxy may return HTML on startup. */ }
  if (!response.ok) {
    if (response.status === 401 && token) clearSession()
    throw new Error(json?.message || json?.detail || json?.error?.message || (typeof json?.error === 'string' ? json.error : `请求失败（HTTP ${response.status}）`))
  }
  return json as T
}

export async function resume() {
  if (sessionStorage.getItem(tokenName)) user.value = await request<User>('/me')
}

export async function authenticate(mode: string, email: string, password: string) {
  const result = await request<{token: string; user: User}>(`/auth/${mode}`, 'POST', {email, password})
  sessionStorage.setItem(tokenName, result.token)
  user.value = result.user
  location.hash = 'overview'
}

export function query(values: Record<string, unknown>) {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(values)) if (value !== '' && value != null) params.set(key, String(value))
  return params.size ? `?${params}` : ''
}

export function message(e: unknown) { return e instanceof Error ? e.message : String(e) }
export async function confirmAction(text: string) {
  try { await ElMessageBox.confirm(text, '确认操作', {type: 'warning', confirmButtonText: '确认', cancelButtonText: '取消'}); return true }
  catch { return false }
}
export async function copy(text: string) {
  try { await navigator.clipboard.writeText(text); ElMessage.success('已复制') }
  catch { ElMessage.warning('浏览器未授予剪贴板权限，可选中文字手动复制') }
}
export function momentText(v: string) {
  if (!v) return '—'
  const date = new Date(v)
  return Number.isNaN(date.getTime()) ? v : date.toLocaleString('zh-CN', {hour12: false, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit'})
}
export function count(v: unknown) { return v == null ? '—' : Number(v).toLocaleString('zh-CN', {maximumFractionDigits: 6}) }
export function statusText(v: unknown) {
  const labels: Record<string, string> = {SUCCESS:'成功',FAILED:'失败',CANCELLED:'已取消',TIMEOUT:'超时',SETTLED:'已结算',NO_CHARGE:'零消费',NEEDS_REVIEW:'待核对',REPORTED:'实报',ESTIMATED:'估算',MISSING:'缺失',PARTIAL:'不完整',ADMIN:'管理员',USER:'用户',USAGE:'调用消费',INITIAL:'初始额度',ADJUSTMENT:'管理员调整'}
  return labels[String(v)] || String(v ?? '—')
}
