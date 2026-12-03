import { test as base } from '@playwright/test'
import type { Page, Route } from '@playwright/test'
import type {
  Account,
  ConfigStatus,
  CreatedInvitation,
  CreatedKey,
  Key,
  Mapping,
  Member,
  Model,
  Pool,
  RequestDetail,
  SessionMember,
  Usage,
} from '../src/types'

const now = new Date().toISOString()
const member: SessionMember = {
  id: 'me',
  name: '小林',
  role: 'admin',
  email: 'test@example.local',
  enabled: true,
  created_at: now,
}
const pool: Pool = {
  id: 'pool-1',
  name: '北岸站',
  base_url: 'https://upstream.invalid/v1',
  headers: {},
  secret_header_names: [],
  enabled: true,
  created_at: now,
  config_version: 5,
  runtime: {
    status: 'healthy',
    health: 1,
    current_concurrency: null,
    cooldown_until: null,
    observed_at: now,
  },
}
const account: Account = {
  id: 'account-1',
  pool_id: pool.id,
  owner_id: member.id,
  name: '小林的账号',
  max_concurrency: 3,
  enabled: true,
  created_at: now,
  config_version: 5,
  runtime: {
    status: 'cooldown',
    health: 0.3,
    current_concurrency: 1,
    cooldown_until: null,
    observed_at: '2020-01-01T00:00:00Z',
  },
}
const model: Model = {
  id: 'model-1',
  name: '团队模型',
  enabled: true,
  created_at: now,
  config_version: 5,
  published: false,
  enabled_account_count: 0,
  availability: 'no_accounts',
}
const request: RequestDetail = {
  request_id: 'req-one',
  member_id: 'me',
  key_id: 'key-1',
  model_id: 'model-1',
  model_name: model.name,
  pool_id: pool.id,
  account_id: account.id,
  owner_id: 'owner',
  member_name: '小林',
  owner_name: '小陈',
  pool_name: pool.name,
  account_name: account.name,
  protocol: 'messages',
  operation: 'generate',
  status: 'upstream_error',
  error_class: 'provider_error',
  started_at: now,
  finished_at: now,
  latency_ms: 13,
  http_status: 200,
  upstream_status: 200,
  upstream_request_id: 'provider-abc',
  input_tokens: 21,
  output_tokens: null,
  cache_read_tokens: null,
  cache_write_tokens: null,
  usage_source: 'reported',
  instance_id: 'gw-one',
  native: { error: { type: 'stream_error' } },
}
const usage: Usage = {
  requests: 1,
  succeeded: 0,
  upstream_errors: 1,
  input_tokens: 21,
  output_tokens: null,
  cache_read_tokens: null,
  cache_write_tokens: null,
  reported: 1,
  estimated: 0,
  missing: 0,
  trend: [{ day: '2026-12-03', requests: 1, succeeded: 0, upstream_errors: 1 }],
}

function publicMember({ id, name, role, enabled, created_at }: Member): Member {
  return { id, name, role, enabled, created_at }
}

export class ApiFixture {
  member: SessionMember | null = { ...member }
  members = [publicMember(member), publicMember({ ...member, id: 'owner', name: '小陈', role: 'member' })]
  pools = [{ ...pool }]
  accounts = [{ ...account }]
  models = [{ ...model }]
  keys: Key[] = []
  invitation: CreatedInvitation | null = null
  mappings: Mapping[] = []
  requests = Array.from({ length: 13 }, (_, i) => ({
    ...request,
    request_id: i === 0 ? request.request_id : `req-${i + 1}`,
  }))
  config: ConfigStatus = {
    version: 5,
    published_version: 5,
    instances: [{ instance_id: 'gw-one', boot_id: 'boot-one', online: true, config_version: 4,
      last_seen_at: now, version: 4, status: 'applied', observed_at: now, error: null }],
  }
  calls: Array<{ method: string; path: string; query: URLSearchParams; body: Record<string, unknown> }> =
    []
  errorPath = ''
  waitPath = ''
  resume: (() => void) | null = null
  async install(page: Page) {
    await page.route('**/api/**', (route) => this.respond(route))
  }
  async respond(route: Route) {
    const url = new URL(route.request().url()),
      path = url.pathname.slice(4),
      query = url.searchParams,
      method = route.request().method()
    const body: Record<string, unknown> = route.request().postDataJSON() ?? {}
    this.calls.push({ method, path, query, body })
    const send = (json: unknown, status = 200) => route.fulfill({ status, json })
    if (this.waitPath === path)
      await new Promise<void>((resolve) => {
        this.resume = resolve
      })
    if (this.errorPath === path) return send({ error: { message: '测试中的读取失败' } }, 502)
    if (path === '/auth/me' && method === 'PATCH' && this.member) {
      this.member.name = String(body.name)
      const match = this.members.find(m => m.id === this.member!.id)!
      match.name = this.member.name
      return send(this.member)
    }
    if (path === '/auth/me')
      return this.member ? send(this.member) : send({ error: { message: '未登录' } }, 401)
    if (path === '/auth/login') {
      this.member = { ...member }
      return send(this.member)
    }
    if (path === '/invitations' && method === 'POST') {
      if (this.member?.role !== 'admin') return send({error: {message:'无此权限'}}, 403)
      this.invitation = { id: 'fixture-invitation', code: 'fixture-invite-code', created_at: now }
      return send(this.invitation, 201)
    }
    if (path === '/auth/register') {
      if (!this.invitation || body.invite_code !== this.invitation.code) {
        return send({ error: { code: 'invalid_invite', message: 'Invitation code is invalid or already used' } }, 400)
      }
      this.invitation = null
      const email = String(body.email)
      this.member = { ...member, id: 'invited', name: String(body.name ?? email.split('@')[0]), email, role: 'member' }
      this.members.push(publicMember(this.member))
      return send(this.member)
    }
    if (path === '/auth/logout') {
      this.member = null
      return route.fulfill({ status: 204 })
    }
    if (path === '/config/status') return send(this.config)
    if (path === '/usage') return send(usage)
    if (path === '/runtime/summary') {
      const counts = { healthy: 1, degraded: 0, cooldown: 0, unavailable: 0, unknown: 0 }
      return send({ pools: counts, accounts: counts })
    }
    const paginate = <T>(rows: T[]) => {
      const p = Number(query.get('page') ?? 1),
        s = Number(query.get('size') ?? 20)
      return send({ items: rows.slice((p - 1) * s, p * s), total: rows.length, page: p, size: s })
    }
    if (path === '/runtime/history') return paginate([])
    if (path === '/members') return paginate(this.members)
    if (path === '/pools' && method === 'GET') return paginate(this.pools)
    if ((path === '/pools' && method === 'POST') || (path.startsWith('/pools/') && method === 'PATCH')) {
      const p = method === 'POST'
        ? { ...pool, id: `pool-${this.pools.length + 1}`, secret_header_names: [] as string[] }
        : this.pools.find(item => `/pools/${item.id}` === path)!
      if (method === 'POST') this.pools.push(p)
      Object.assign(p, { name: body.name, base_url: body.base_url, headers: body.headers })
      const names = new Set(p.secret_header_names)
      for (const key of Object.keys(body.secret_headers ?? {})) names.add(key)
      for (const key of (body.remove_secret_headers ?? []) as string[]) names.delete(key)
      p.secret_header_names = [...names]
      return send(p)
    }
    if (path === '/models') return paginate(this.models)
    if (path === '/mappings' && method === 'GET')
      return paginate(this.mappings.filter(m => !query.get('model_id') || query.get('model_id') === m.model_id))
    if (path === '/mappings' && method === 'POST') {
      const mapping: Mapping = { id: 'mapping-new', model_id: String(body.model_id), pool_id: String(body.pool_id),
        protocol: body.protocol as Mapping['protocol'], capabilities: [], upstream_model: String(body.upstream_model),
        enabled: true, config_version: 5, created_at: now }
      this.mappings.push(mapping)
      const m = this.models.find(item => item.id === mapping.model_id)!
      m.published = true
      return send(mapping, 201)
    }
    if (path === '/accounts' && method === 'GET')
      return paginate(
        this.accounts.filter((a) => !query.get('pool_id') || query.get('pool_id') === a.pool_id),
      )
    if (path === '/accounts/account-1' && method === 'PATCH') {
      this.accounts[0] = {
        ...this.accounts[0],
        name: String(body.name ?? account.name),
        max_concurrency: Number(body.max_concurrency ?? 3),
      }
      return send(this.accounts[0])
    }
    if (path === '/keys' && method === 'GET') return paginate(this.keys)
    if (path === '/keys' && method === 'POST') {
      const k: Key = {
        id: 'key-1',
        name: String(body.name),
        created_at: now,
        enabled: true,
        prefix: 'fixture-',
      }
      this.keys.push(k)
      const created: CreatedKey = { ...k, token: 'fixture-only-secret' }
      return send(created)
    }
    if (path === '/keys/key-1' && method === 'DELETE') {
      this.keys[0].enabled = false
      return route.fulfill({ status: 204 })
    }
    if (path === '/requests' || path.startsWith('/requests/')) {
      const requests = this.requests.map(r => ({ ...r,
        member_name: this.members.find(m => m.id === r.member_id)?.name ?? null,
        owner_name: this.members.find(m => m.id === r.owner_id)?.name ?? null,
      }))
      if (path === '/requests') return paginate(requests.filter(r => !query.get('status') || r.status === query.get('status')))
      const found = requests.find((r) => `/requests/${r.request_id}` === path)
      return found ? send(found) : send({ error: { message: '记录不存在' } }, 404)
    }
    return send({ error: { message: '未识别的测试请求' } }, 404)
  }
}
export const test = base.extend<{ api: ApiFixture }>({
  api: async ({ page }, use) => {
    const api = new ApiFixture()
    await api.install(page)
    await use(api)
  },
})
