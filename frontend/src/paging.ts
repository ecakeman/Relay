import { onMounted, ref } from 'vue'
import {message, query, request, type Page, type Row} from './api'

export function usePaged(path: string, filters: () => Record<string, unknown> = () => ({})) {
  const rows = ref<Row[]>([]), total = ref(0), page = ref(1), size = 20, loading = ref(false), error = ref('')
  let revision = 0
  async function load(next = page.value) {
    const ticket = ++revision
    page.value = next; loading.value = true; error.value = ''
    try {
      const data = await request<Page>(path + query({...filters(), page: next, size}))
      if (ticket === revision) {rows.value = data.items; total.value = data.total}
    } catch(e) {if (ticket === revision) error.value = message(e)}
    finally {if (ticket === revision) loading.value = false}
  }
  onMounted(() => load(1))
  return {rows, total, page, size, loading, error, load}
}
