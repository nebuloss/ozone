import { noteServedBuild } from './update'
/* The API, typed. Every call goes through request(), which adds the CSRF
   header to changes and turns a non-2xx answer into an ApiError carrying
   the server's message, so a page can show it as it is. */

/** The address is left out before login. */
export type AgentRef = { name: string; address?: string }

export type Session = {
  user: string
  csrf: string
  version: string
  agent: AgentRef | null
  dns: boolean
}

/** What GET /api/session says when nobody is signed in. */
export type SignedOut = { agent: AgentRef | null; version?: string; needs_setup?: boolean; min_password_len?: number }

export type Cert = {
  name: string
  cert: string
  key: string
  names: string[]
  not_after: string | null
  days_left: number
  issuer: string
  error?: string
  expired: boolean
  soon: boolean
  used_by: string[]
  covers?: boolean
}

export type Site = {
  name: string
  upstream: string
  certificate: string
  websocket_upstream: string
  tls_insecure_upstream: boolean
  /** Other names, each redirected to the site: a single label (http://pdf/) or a name under a zone. */
  aliases: string[]
  block_exploits: boolean
  /** The largest request body, in MiB; 0 is no limit. */
  max_body_mb: number
  redirects: Redirect[]
  /** The websocket upstream's errors answered with the site's page, as 404. */
  websocket_fallback: boolean
  /** Requests the site must keep answering: a change that breaks one that passed is undone. */
  health_checks: HealthCheck[]
  https: boolean
  cert?: Cert
  problem?: string
}

/** An exact path of a site sent elsewhere. */
export type Redirect = { path: string; to: string; code?: number }

/** GET path, from the agent, answered with status (omitted: any answer below 500). */
export type HealthCheck = { path: string; status?: number }

export type SiteInput = Pick<
  Site,
  'name' | 'upstream' | 'certificate' | 'websocket_upstream' | 'tls_insecure_upstream' | 'aliases' | 'block_exploits' | 'max_body_mb' | 'redirects' | 'websocket_fallback' | 'health_checks'
>

export type CheckState = 'ok' | 'fail' | 'info'

export type Group = {
  subject: string
  kind: 'agent' | 'site' | 'server'
  state: CheckState
  checks: { state: CheckState; detail: string }[]
}

/** One site as its page reads it: the zones its names may be under, and its checks from the agent's last report (null before the first). */
export type SiteDetail = Site & { zones: string[]; checks: Group | null; checked_at?: string }

export type Overview = {
  version: string
  problems: number
  groups: Group[]
  info: string[]
  sites: number
  https: number
  certificates: number
  next_expiry: Cert | null
  dns: { listen: string[]; servers: number } | null
  checked_at: string
  error?: string
}

export type Upstream = { proto: string; addr: string; server_name?: string }

export type DNSName = { name: string; type: string; value: string; site: boolean }

export type DNSRecord = { id: number; name: string; type: string; value: string; group_id: number }

/** Static records, grouped under a name only to keep them organised. */
export type RecordGroup = { id: number; name: string; records: Omit<DNSRecord, 'group_id'>[] }
export type RecordInput = Omit<DNSRecord, 'id'>

export type DNSServer = {
  id: number
  name: string
  upstreams: Upstream[]
  /** The names it answers, each with everything under it. Empty: a default. */
  names: string[]
  /** Names under those it doesn't answer: they go to the next server. */
  except: string[]
  /** An answer inside these is taken as the server failing. */
  reject: string[]
  no_fallback: boolean
  position: number
}
export type ServerInput = Omit<DNSServer, 'id'>

export type ZoneMode = 'authoritative' | 'explicit' | 'none'

export type DNS = {
  enabled: boolean
  listen: string[]
  allow: string[]
  rate_limit: number
  zones: { suffix: string; mode: ZoneMode; names: DNSName[] }[]
  groups: RecordGroup[]
  records: DNSRecord[]
  servers: DNSServer[]
}

export type DNSSettings = { enabled: boolean; listen: string[]; allow: string[]; /** queries a second per client; 0 is no limit */ rate_limit: number }

export type Answer = {
  name: string
  type: string
  rcode: string
  result: string
  values: string[]
  took_ms: number
  server?: string
  /** Asked of one server: its answer fell in its reject list. */
  rejected?: boolean
}

export type LogEntry = {
  seq: number
  /** Names the entry for its own page (/logs/r/<id>), as long as the agent holds it. */
  id: string
  time: string
  kind: 'http' | 'dns'
  client: string
  host: string
  method?: string
  uri?: string
  proto?: string
  tls?: boolean
  status?: number
  size?: number
  duration_ms: number
  user_agent?: string
  referer?: string
  qtype?: string
  result?: string
  rcode?: string
  error?: string
  server?: string
  /** Only from api.logEntry: lists leave it out. */
  detail?: LogDetail
}

/** One header line; a sensitive one's value is masked (•••). */
export type LogHeader = { name: string; value: string }

/** One record of a DNS answer. */
export type LogRecord = { name: string; type: string; ttl: number; value: string }

/** What only an entry's own page shows. Every list is capped by the agent; *_omitted counts what it left out. */
export type LogDetail = {
  request_headers?: LogHeader[]
  request_headers_omitted?: number
  response_headers?: LogHeader[]
  response_headers_omitted?: number
  /** The request body's size. */
  bytes_read?: number
  upstream?: string
  upstream_status?: number
  /** How long the upstream took to send its headers. */
  upstream_ms?: number
  answer?: LogRecord[]
  answer_omitted?: number
  /** Too big for UDP: sent empty with TC set, for the client to ask again over TCP. */
  truncated?: boolean
}

export type LogPage = { boot: string; entries: LogEntry[]; last: number }

export type Origin = 'file' | 'default' | 'derived'

export type Setting = { group: string; key: string; value: string; origin: Origin; doc: string; href?: string }

export type ConfigView = {
  settings: Setting[]
  path: string
  database: string
  error?: string
}

export type TokenScope = 'read' | 'sites' | 'full'

/** An API token, without its secret, except in the answer to its creation. */
export type ApiToken = {
  name: string
  scope: TokenScope
  /** The secret's first characters, to tell tokens apart. */
  prefix: string
  created: string
  last_used?: string
  secret?: string
}

export class ApiError extends Error {
  status: number
  body: unknown
  constructor(status: number, message: string, body: unknown) {
    super(message)
    this.status = status
    this.body = body
  }
}

let csrf = ''

/** setCSRF is called with each session the server hands out. */
export function setCSRF(token: string) {
  csrf = token
}

/** Called on any 401, so the app can drop back to the login page. */
let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(f: () => void) {
  onUnauthorized = f
}

type Count = { key: string; value: number }
type Process = { started: string; go_version: string; goroutines: number; heap_bytes: number; sys_bytes: number; gc_runs: number }

/** GET /api/diagnostics: how the agent's machinery and this UI are doing. */
export type Diagnostics = {
  agent:
    | (Process & {
        dns: { results: Count[] | null; upstream_failures: Count[] | null; cache_entries: number } | null
        log: { held: number; capacity: number; total: number; oldest?: string }
      })
    | null
  agent_error?: string
  applied: boolean | null
  checks: { at?: string; took_ms: number; runs: number; running: boolean; ok: number; failing: number; error?: string }
  ui: Process
  live: { streams: number; topics: { topic: string; changes: number; notices: number; streams: number }[] }
  sessions: number
}

/** A problem the agent has now, from its checks, certificates or configuration. */
export type Notice = {
  id: string
  severity: 'error' | 'warn' | 'info'
  kind: 'agent' | 'site' | 'server' | 'certificate'
  title: string
  detail?: string
  link?: string
  since?: string
  read?: string
}

async function request<T>(method: string, path: string, body?: unknown, quiet401 = false): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (method !== 'GET') headers['X-CSRF-Token'] = csrf
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: 'same-origin',
  })
  noteServedBuild(res.headers.get('X-Ozone-UI'))
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let data: unknown = undefined
  try {
    data = text === '' ? undefined : JSON.parse(text)
  } catch {
    data = text
  }
  if (!res.ok) {
    const message =
      typeof data === 'object' && data !== null && 'error' in data
        ? String((data as { error: unknown }).error)
        : `${res.status} ${res.statusText}`
    if (res.status === 401 && !quiet401) onUnauthorized()
    throw new ApiError(res.status, message, data)
  }
  return data as T
}

const enc = encodeURIComponent

export const api = {
  session: () => request<Session>('GET', '/api/session', undefined, true),
  login: (password: string) => request<Session>('POST', '/api/login', { password }, true),
  logout: () => request<void>('POST', '/api/logout'),

  /** How the agent's machinery, the checks and this UI are doing, now. */
  diagnostics: () => request<Diagnostics>('GET', '/api/diagnostics'),
  notices: () => request<{ notices: Notice[] }>('GET', '/api/notices').then((r) => r.notices),
  markNotices: (ids: string[]) => request<void>('POST', '/api/notices/read', { ids }),
  overview: () => request<Overview>('GET', '/api/overview'),
  apply: () => request<void>('POST', '/api/apply'),
  tokens: () => request<{ tokens: ApiToken[] }>('GET', '/api/tokens').then((r) => r.tokens),
  addToken: (name: string, scope: TokenScope) => request<ApiToken>('POST', '/api/tokens', { name, scope }),
  removeToken: (name: string) => request<void>('DELETE', `/api/tokens/${encodeURIComponent(name)}`),

  sites: () => request<{ zones: string[]; sites: Site[] }>('GET', '/api/sites'),
  /** One site, with what its page shows besides: the zones, and its last checks. */
  site: (name: string) => request<SiteDetail>('GET', `/api/sites/${enc(name)}`),
  createSite: (s: SiteInput) => request<Site>('POST', '/api/sites', s),
  updateSite: (name: string, s: SiteInput) => request<Site>('PUT', `/api/sites/${enc(name)}`, s),
  deleteSite: (name: string) => request<void>('DELETE', `/api/sites/${enc(name)}`),

  certificates: (forName?: string) =>
    request<Cert[]>('GET', '/api/certificates' + (forName ? `?for=${enc(forName)}` : '')),
  certificate: (name: string) => request<Cert>('GET', `/api/certificates/${enc(name)}`),

  dns: () => request<DNS>('GET', '/api/dns'),
  settings: () => request<{ proxy_protocol: string[] }>('GET', '/api/settings'),
  saveSettings: (s: { proxy_protocol: string[] }) => request<{ proxy_protocol: string[] }>('PUT', '/api/settings', s),
  dnsSettings: (s: DNSSettings) => request<void>('PUT', '/api/dns/settings', s),
  createServer: (x: ServerInput) => request<DNSServer>('POST', '/api/dns/servers', x),
  updateServer: (id: number, x: ServerInput) => request<DNSServer>('PUT', `/api/dns/servers/${id}`, x),
  deleteServer: (id: number) => request<void>('DELETE', `/api/dns/servers/${id}`),
  createGroup: (name: string) => request<RecordGroup>('POST', '/api/dns/groups', { name }),
  updateGroup: (id: number, name: string) => request<RecordGroup>('PUT', `/api/dns/groups/${id}`, { name }),
  deleteGroup: (id: number) => request<void>('DELETE', `/api/dns/groups/${id}`),
  createRecord: (r: RecordInput) => request<DNSRecord>('POST', '/api/dns/records', r),
  updateRecord: (id: number, r: RecordInput) => request<DNSRecord>('PUT', `/api/dns/records/${id}`, r),
  deleteRecord: (id: number) => request<void>('DELETE', `/api/dns/records/${id}`),
  /** As a client would be answered, or with server, asked of that one server only. */
  lookup: (name: string, type: string, server?: number) =>
    request<Answer>('GET', `/api/dns/lookup?name=${enc(name)}&type=${enc(type)}` + (server === undefined ? '' : `&server=${server}`)),
  config: () => request<ConfigView>('GET', '/api/config'),
  /**
   * The newest tail entries (default 500), or with after those after it,
   * oldest first; with host, only that site's, filtered before the tail.
   */
  logs: ({ after, tail, host }: { after?: number; tail?: number; host?: string } = {}) => {
    const q = new URLSearchParams()
    if (after !== undefined) q.set('after', String(after))
    else if (tail !== undefined) q.set('tail', String(tail))
    if (host) q.set('host', host)
    const s = q.toString()
    return request<LogPage>('GET', '/api/logs' + (s ? `?${s}` : ''))
  },
  /** One entry, with its detail; an ApiError with status 404 once the agent no longer holds it. */
  logEntry: (id: string) => request<LogEntry>('GET', `/api/logs/${enc(id)}`),
}
