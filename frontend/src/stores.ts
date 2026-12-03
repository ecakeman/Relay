import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import axios from 'axios'
import { api, errorText } from './api'
import type { ConfigStatus, SessionMember } from './types'

export const useSession = defineStore('session', () => {
  const member = ref<SessionMember | null>(null)
  const starting = ref(true)
  const error = ref('')
  const admin = computed(() => member.value?.role === 'admin')
  async function restore() {
    starting.value = true
    error.value = ''
    try {
      member.value = await api.get<SessionMember>('/auth/me')
    } catch (cause) {
      member.value = null
      if (!axios.isAxiosError(cause) || cause.response?.status !== 401) error.value = errorText(cause)
    } finally {
      starting.value = false
    }
  }
  return { member, starting, error, admin, restore }
})

export const useConfig = defineStore('configuration', () => {
  const status = ref<ConfigStatus | null>(null)
  const error = ref('')
  const busy = ref(false)
  async function refresh() {
    if (busy.value) return
    busy.value = true
    try {
      status.value = await api.get<ConfigStatus>('/config/status')
      error.value = ''
    } catch (cause) {
      error.value = errorText(cause)
    } finally {
      busy.value = false
    }
  }
  return { status, error, busy, refresh }
})
