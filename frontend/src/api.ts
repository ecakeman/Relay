import axios from 'axios'
import type { Filters, Page } from './types'

const client = axios.create({ baseURL: '/api', withCredentials: true, timeout: 15000 })

client.interceptors.response.use(
  (response) => response,
  (error) => {
    if (
      axios.isAxiosError(error) &&
      error.response?.status === 401 &&
      !error.config?.url?.startsWith('/auth/')
    ) {
      window.dispatchEvent(new Event('relay:session-expired'))
    }
    return Promise.reject(error)
  },
)

export const api = {
  async get<T>(path: string, params?: Filters) {
    return (await client.get<T>(path, { params })).data
  },
  async page<T>(path: string, page: number, size: number, params: Filters = {}) {
    return (await client.get<Page<T>>(path, { params: { ...params, page, size } })).data
  },
  async post<T>(path: string, data?: object) {
    return (await client.post<T>(path, data)).data
  },
  async patch<T>(path: string, data: object) {
    return (await client.patch<T>(path, data)).data
  },
  async remove(path: string) {
    await client.delete(path)
  },
}

export function errorText(error: unknown): string {
  if (axios.isAxiosError(error)) {
    const failure = error.response?.data?.error
    if (failure?.code === 'invalid_invite') return '邀请码无效或已使用'
    const message = failure?.message
    if (typeof message === 'string' && message) return message
    if (error.response?.status === 403) return '当前成员没有这项权限。'
    if (error.response?.status) return `请求失败（HTTP ${error.response.status}）。`
    return '无法连接管理服务，请检查网络后重试。'
  }
  return error instanceof Error ? error.message : '操作失败，请重试。'
}
