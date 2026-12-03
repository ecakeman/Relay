export interface Page<T> {
  items: T[]
  total: number
  page: number
  size: number
}
export interface Named {
  id: string
  name: string
}
export interface Member extends Named {
  role: 'admin' | 'member'
  enabled: boolean
  created_at: string
}
export interface SessionMember extends Member { email: string }
export interface LoginInput { email: string; password: string }
export interface RegistrationInput extends LoginInput { invite_code: string; name?: string }
export interface CreatedInvitation { id: string; code: string; created_at: string }
export interface Key extends Named {
  prefix: string
  enabled: boolean
  created_at: string
}
export interface CreatedKey extends Key {
  token: string
}
export type RuntimeStatus = 'healthy' | 'degraded' | 'cooldown' | 'unavailable' | 'unknown'
export interface Runtime {
  status: RuntimeStatus
  health: number | null
  current_concurrency: number | null
  cooldown_until: string | null
  observed_at: string
}
export interface Configured extends Named {
  enabled: boolean
  created_at: string
  config_version: number
}
export interface Pool extends Configured {
  base_url: string
  headers: Record<string, string>
  secret_header_names: string[]
  runtime: Runtime | null
}
export interface Account extends Configured {
  pool_id: string
  owner_id: string
  max_concurrency: number
  runtime: Runtime | null
}
export interface Model extends Configured {
  published: boolean
  enabled_account_count: number
  availability: 'available' | 'no_accounts' | 'at_capacity' | 'unhealthy' | 'unknown'
}
export type Protocol = 'chat' | 'responses' | 'messages'
export type Capability = 'stream' | 'tools' | 'stateful'
export interface Mapping {
  id: string
  model_id: string
  pool_id: string
  upstream_model: string
  protocol: Protocol
  enabled: boolean
  capabilities: Capability[]
  created_at: string
  config_version: number
}
export interface InstanceAck {
  instance_id: string
  boot_id: string | null
  online: boolean
  last_seen_at: string | null
  config_version: number | null
  version: number | null
  status: 'applied' | 'rejected' | null
  observed_at: string | null
  error: string | null
}
export interface ConfigStatus {
  version: number
  published_version: number
  instances: InstanceAck[]
}
export type RequestStatus = 'succeeded' | 'upstream_error' | 'cancelled' | 'interrupted' | 'rejected'
export type Source = 'reported' | 'estimated' | 'missing'
export interface RequestRecord {
  request_id: string
  member_id: string | null
  key_id: string | null
  model_id: string | null
  model_name: string | null
  pool_id: string | null
  account_id: string | null
  owner_id: string | null
  protocol: Protocol | null
  member_name: string | null
  pool_name: string | null
  account_name: string | null
  owner_name: string | null
  operation: 'generate' | 'count_tokens'
  status: RequestStatus
  error_class: string | null
  started_at: string
  finished_at: string | null
  latency_ms: number | null
  http_status: number | null
  upstream_status: number | null
  upstream_request_id: string | null
  input_tokens: number | null
  output_tokens: number | null
  cache_read_tokens: number | null
  cache_write_tokens: number | null
  usage_source: Source
  instance_id: string | null
}
export interface RequestDetail extends RequestRecord {
  native: Record<string, unknown> | null
}
export interface Usage {
  requests: number
  succeeded: number
  upstream_errors: number
  input_tokens: number | null
  output_tokens: number | null
  cache_read_tokens: number | null
  cache_write_tokens: number | null
  reported: number
  estimated: number
  missing: number
  trend: Array<{ day: string; requests: number; succeeded: number; upstream_errors: number }>
}
export type Filters = Record<string, string | number | undefined>
