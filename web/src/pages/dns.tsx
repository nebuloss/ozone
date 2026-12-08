import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, type Answer, type DNSRecord, type DNSSettings, type DNSServer, type RecordGroup, type RecordInput, type ServerInput, type Upstream } from '../api'
import { Icon } from '../icons'
import {
  Banner,
  Card,
  CardTitle,
  Chip,
  Dialog,
  Empty,
  Field,
  FilledButton,
  IconButton,
  List,
  ListField,
  Scroll,
  ListRow,
  PageHeader,
  SectionTitle,
  SelectField,
  Spinner,
  Switch,
  TextButton,
  TonalButton,
  useConfirm,
  useLoad,
  useSnack,
  SearchField,
} from '../kit'
import { READS } from '../live'
import { dnsHref, dnsSearchHref } from '../route'
import { Link, navigate, siteHref, useLocation } from '../router'

/*
 * DNS, like the sites: a list of servers, each named (Cloudflare, Quad9,
 * ZEETIM-DNS) with the names it answers, those it doesn't, and the answers
 * it may not give. The agent's own zones are listed the same way, then its
 * static records. Every one of them is edited here.
 */

export function useDNS() {
  return useLoad(() => api.dns(), [], READS.dns)
}

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

function Upstreams({ list }: { list: Upstream[] }) {
  return (
    <>
      {list.map((u) => (
        <Chip key={u.proto + u.addr} mono tone={u.proto === 'tls' ? 'accent' : 'plain'} title={u.server_name}>
          {u.proto === 'tls' && <Icon name="lock" className="size-3.5" />}
          {u.addr}
        </Chip>
      ))}
    </>
  )
}

function serverSub(x: DNSServer) {
  if (x.names.length === 0) return 'Every name'
  return `Only ${x.names.join(', ')}`
}

const looksLikeName = (q: string) => /^[a-z0-9*-]+(\.[a-z0-9-]+)+\.?$/i.test(q.trim())
const under = (name: string, domain: string) => name === domain || name.endsWith(`.${domain}`)

/** Which part of the DNS the search covers: everything, the agent's own names, the upstream servers, or one server. */
type Scope = 'all' | 'internal' | 'external' | `server:${number}`
const isScope = (v: string | null): v is Scope => v === 'all' || v === 'internal' || v === 'external' || /^server:\d+$/.test(v ?? '')

/** /dns: one search over it all, filtering what is listed as it is typed. */
export function DNSPage() {
  const { data, error, loading } = useDNS()
  const { query } = useLocation()
  const [q, setQ] = useState(query.get('q') ?? '')
  const [scope, setScope] = useState<Scope>(() => (isScope(query.get('in')) ? (query.get('in') as Scope) : 'all'))
  const [adding, setAdding] = useState<'internal' | 'server' | null>(null)

  // A link here (a site's or a server's look up, or the rail) sets the search.
  const linked = query.toString()
  useEffect(() => {
    const p = new URLSearchParams(linked)
    const s = p.get('in')
    setQ(p.get('q') ?? '')
    setScope(isScope(s) ? s : 'all')
  }, [linked])

  // The address follows the search, so Back and a reload keep it.
  useEffect(() => {
    const p = new URLSearchParams()
    if (q !== '') p.set('q', q)
    if (scope !== 'all') p.set('in', scope)
    const s = p.toString()
    window.history.replaceState(null, '', '/dns' + (s ? `?${s}` : ''))
  }, [q, scope])

  const t = q.trim().toLowerCase().replace(/\.$/, '')
  const whole = looksLikeName(t)
  const has = (...xs: string[]) => t === '' || xs.some((x) => x.toLowerCase().includes(t))
  const sorted = useMemo(
    () => [...(data?.servers ?? [])].sort((a, b) => Number(a.names.length === 0) - Number(b.names.length === 0) || a.position - b.position),
    [data],
  )
  const only = scope.startsWith('server:') ? Number(scope.slice(7)) : undefined
  const routed = whole ? routeOf(t, sorted) : undefined
  const showInternal = scope === 'all' || scope === 'internal'
  const showExternal = scope !== 'internal'

  const siteNames = (data?.zones ?? []).flatMap((z) => z.names.map((n) => n.name))
  const sitesHit = siteNames.filter((n) => has(n))
  const showSites = t === '' || has('sites') || sitesHit.length > 0
  const groups = (data?.groups ?? []).filter((g) => has(g.name, ...g.records.flatMap((r) => [r.name, r.value])))
  const servers = sorted.filter(
    (x) => (only === undefined || x.id === only) && (routed?.id === x.id || has(x.name, ...x.names, ...x.except, ...x.upstreams.map((u) => u.addr))),
  )

  // A whole name is asked live: of the agent, as a client would be
  // answered, or of the server the scope names (External: the one the
  // agent would pick).
  const target: { via?: number; label: string } | null = !whole
    ? null
    : scope === 'all' || scope === 'internal'
      ? { label: 'this agent' }
      : scope === 'external'
        ? routed
          ? { via: routed.id, label: routed.name }
          : null
        : { via: only, label: sorted.find((x) => x.id === only)?.name ?? 'this server' }
  const answer = useAnswer(whole ? t : '', target?.via, target !== null)

  const scopes: { id: Scope; label: string }[] = [
    { id: 'all', label: 'All' },
    { id: 'internal', label: 'Internal' },
    { id: 'external', label: 'External' },
    ...sorted.map((x) => ({ id: `server:${x.id}` as Scope, label: x.name })),
  ]
  const nothing = (!showInternal || (!showSites && groups.length === 0)) && (!showExternal || servers.length === 0)

  return (
    <>
      <PageHeader title="DNS" subtitle="Who answers each name: this agent for its sites and records, the upstream servers for the rest." />
      {error && <Banner tone="error">{error}</Banner>}
      {loading && !data && <Spinner />}
      {data && (
        <div className="flex min-h-0 flex-1 flex-col gap-8">
          {!data.enabled && (
            <Banner tone="warn">
              DNS is off: this agent answers no queries. Switch it on in <Link to="/settings/dns">Settings › DNS</Link>.
            </Banner>
          )}
          <div className="grid gap-3">
            <SearchField value={q} onChange={setQ} placeholder="Search names, records, servers" />
            <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label="Search in">
              {scopes.map((s) => (
                <button
                  key={s.id}
                  type="button"
                  role="radio"
                  aria-checked={scope === s.id}
                  onClick={() => setScope(s.id)}
                  className={`state-layer h-8 cursor-pointer rounded-[var(--radius-md3-s)] border px-3 text-[13px] font-medium ${
                    scope === s.id ? 'border-transparent bg-secondary-container text-on-secondary-container' : 'border-outline-variant bg-transparent text-on-surface-variant'
                  }`}
                >
                  {s.label}
                </button>
              ))}
            </div>
            {target && (
              <div>
                {answer.busy && !answer.value && <Spinner label={`Asking ${target.label}`} />}
                {answer.error && <Banner tone="error">{answer.error}</Banner>}
                {answer.value && <AnswerCard answer={answer.value} source={sourceOf(answer.value, data)} />}
              </div>
            )}
          </div>

          <Scroll>
          <div className="grid gap-8">
          {nothing && <Empty>Nothing matches.</Empty>}

          {showInternal && (showSites || groups.length > 0 || t === '') && (
            <section>
              <SectionTitle
                aside={
                  t === '' && (
                    <TonalButton icon="add" onClick={() => setAdding('internal')}>
                      Add
                    </TonalButton>
                  )
                }
              >
                Internal DNS
              </SectionTitle>
              <List>
                {showSites && (
                  <ListRow
                    icon="globe"
                    tone="primary"
                    title="Sites"
                    to="/dns/sites"
                    sub={
                      t === '' || sitesHit.length === 0
                        ? `Each site's name, answered with this agent's address · ${siteNames.length} name${siteNames.length === 1 ? '' : 's'}`
                        : sitesHit.slice(0, 3).join(', ') + (sitesHit.length > 3 ? ` and ${sitesHit.length - 3} more` : '')
                    }
                    chips={<Chip title="Built from the Sites list: it can't be edited here">built-in</Chip>}
                  />
                )}
                {groups.map((g) => {
                  const recs = t === '' || has(g.name) ? g.records : g.records.filter((r) => has(r.name, r.value))
                  return (
                    <ListRow
                      key={g.id}
                      icon="dns"
                      tone="ok"
                      title={g.name}
                      to={dnsHref('groups', g.name)}
                      sub={
                        recs.length === 0
                          ? 'No records yet'
                          : recs
                              .slice(0, 3)
                              .map((r) => r.name)
                              .join(', ') + (recs.length > 3 ? ` and ${recs.length - 3} more` : '')
                      }
                      chips={<Chip>{g.records.length} record{g.records.length === 1 ? '' : 's'}</Chip>}
                    />
                  )
                })}
              </List>
            </section>
          )}

          {showExternal && (servers.length > 0 || t === '') && (
            <section>
              <SectionTitle
                aside={
                  t === '' && (
                    <TonalButton icon="add" onClick={() => setAdding('server')}>
                      Add
                    </TonalButton>
                  )
                }
              >
                Upstream servers
              </SectionTitle>
              {servers.length === 0 ? (
                <Empty action={<FilledButton icon="add" onClick={() => setAdding('server')}>Add a server</FilledButton>}>
                  No servers: names outside the agent's own are refused.
                </Empty>
              ) : (
                <List>
                  {servers.map((x) => (
                    <ListRow
                      key={x.id}
                      icon={x.names.length === 0 ? 'globe' : 'forward'}
                      tone={x.names.length === 0 ? 'primary' : x.no_fallback ? 'warn' : 'plain'}
                      title={x.name}
                      to={dnsHref('servers', x.name)}
                      sub={routed?.id === x.id ? `Answers ${t}` : serverSub(x)}
                      chips={
                        <>
                          {routed?.id === x.id && <Chip tone="ok">picked for {t}</Chip>}
                          <Upstreams list={x.upstreams} />
                          {x.except.length > 0 && <Chip title={`Not answered by ${x.name}: ${x.except.join(', ')}`}>except {x.except.join(', ')}</Chip>}
                          {x.reject.length > 0 && (
                            <Chip tone="warn" title="Answers with these addresses are refused">
                              rejects {x.reject.join(', ')}
                            </Chip>
                          )}
                          {x.names.length > 0 && x.no_fallback && (
                            <Chip tone="warn" title="Never sent to the default servers: SERVFAIL when this one is down">
                              no fallback
                            </Chip>
                          )}
                        </>
                      }
                    />
                  ))}
                </List>
              )}
            </section>
          )}
          </div>
          </Scroll>
        </div>
      )}
      {adding !== null && <AddDialog what={adding} onClose={() => setAdding(null)} />}
    </>
  )
}

/** The live A answer for a name, asked a moment after the typing stops. */
function useAnswer(name: string, via: number | undefined, ask: boolean) {
  const [value, setValue] = useState<Answer | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    setValue(null)
    setError('')
    if (!ask || name === '') return
    let live = true
    const timer = setTimeout(() => {
      setBusy(true)
      api
        .lookup(name, 'A', via)
        .then((a) => live && setValue(a))
        .catch((e: unknown) => live && setError(errText(e)))
        .finally(() => live && setBusy(false))
    }, 350)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [name, via, ask])
  return { value, error, busy }
}

/**
 * Adding starts with a name, in a dialog Escape closes: a server's name opens
 * its page to fill in the rest; a record group is created at once; a sites
 * zone asks for its domain and is created.
 */
function AddDialog({ what, onClose }: { what: 'internal' | 'server'; onClose: () => void }) {
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const snack = useSnack()
  const go = async () => {
    const n = name.trim()
    if (n === '') return
    if (what === 'server') {
      navigate(`${dnsHref('servers', 'new')}?name=${encodeURIComponent(n)}`)
      return
    }
    setBusy(true)
    setError('')
    try {
      const g = await api.createGroup(n)
      snack(`Created ${g?.name ?? n}.`)
      navigate(dnsHref('groups', g?.name ?? n))
    } catch (e) {
      setError(errText(e))
      setBusy(false)
    }
  }
  return (
    <Dialog
      title={what === 'server' ? 'Add an upstream server' : 'Add a record group'}
      onClose={onClose}
      actions={
        <>
          <TextButton onClick={onClose}>Cancel</TextButton>
          <FilledButton disabled={busy || name.trim() === ''} onClick={() => void go()}>
            {what === 'server' ? 'Continue' : busy ? 'Creating…' : 'Create'}
          </FilledButton>
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault()
          void go()
        }}
      >
        {error && <Banner tone="error" className="mb-4">{error}</Banner>}
        <Field
          label="Name"
          value={name}
          onChange={setName}
          autoFocus
          required
          help={
            what === 'server' ? 'e.g. Cloudflare, Quad9, ZEETIM-DNS. Its addresses and filters come next.' : 'e.g. Zeetim overrides, Lab machines.'
          }
        />
      </form>
    </Dialog>
  )
}

function RecordDialog({ record, groups, group, onClose }: { record: DNSRecord | null; groups: RecordGroup[]; group: number; onClose: () => void }) {
  const [form, setForm] = useState<RecordInput>(
    record ? { name: record.name, type: record.type, value: record.value, group_id: record.group_id } : { name: '', type: 'A', value: '', group_id: group },
  )
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const snack = useSnack()
  const run = async (f: () => Promise<unknown>, done: string) => {
    setBusy(true)
    setError('')
    try {
      await f()
      snack(done)
      onClose()
    } catch (e) {
      setError(errText(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog
      title={record ? 'Edit the record' : 'Add a record'}
      onClose={onClose}
      actions={
        <>
          <TextButton onClick={onClose}>Cancel</TextButton>
          <FilledButton
            disabled={busy || !form.name.trim() || !form.value.trim()}
            onClick={() => void run(() => (record ? api.updateRecord(record.id, form) : api.createRecord(form)), `Saved and applied: ${form.name}.`)}
          >
            {busy ? 'Applying…' : 'Save'}
          </FilledButton>
        </>
      }
    >
      <p className="mt-0 mb-4 text-sm">Answered by this agent for this exact name, before any upstream server is asked.</p>
      {error && <Banner tone="error" className="mb-4">{error}</Banner>}
      <Field label="Name" value={form.name} onChange={(name) => setForm((f) => ({ ...f, name }))} mono autoFocus help="e.g. hermes.insia.net" />
      <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-3">
        <SelectField
          label="Type"
          value={form.type}
          onChange={(type) => setForm((f) => ({ ...f, type }))}
          options={['A', 'AAAA', 'CNAME'].map((t) => ({ id: t, label: t }))}
        />
        <Field
          label={form.type === 'CNAME' ? 'Target' : 'Address'}
          value={form.value}
          onChange={(value) => setForm((f) => ({ ...f, value }))}
          mono
          help={form.type === 'CNAME' ? 'The name it points to.' : form.type === 'AAAA' ? 'An IPv6 address.' : 'An IPv4 address.'}
        />
      </div>
      {groups.length > 1 && (
        <SelectField
          label="Group"
          value={String(form.group_id)}
          onChange={(v) => setForm((f) => ({ ...f, group_id: Number(v) }))}
          options={groups.map((g) => ({ id: String(g.id), label: g.name }))}
        />
      )}
    </Dialog>
  )
}

/** /settings/dns: whether the agent serves DNS, where, and to whom. */
export function DNSSettingsPage() {
  const dns = useDNS()
  const [form, setForm] = useState<DNSSettings | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const snack = useSnack()

  useEffect(() => {
    if (dns.data && !dns.stale && form === null) setForm({ enabled: dns.data.enabled, listen: dns.data.listen, allow: dns.data.allow, rate_limit: dns.data.rate_limit })
  }, [dns.data, dns.stale, form])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!form) return
    setBusy(true)
    setError('')
    try {
      await api.dnsSettings(form)
      snack('DNS settings applied.')
    } catch (err) {
      setError(errText(err))
      window.scrollTo({ top: 0, behavior: 'smooth' })
    } finally {
      setBusy(false)
    }
  }

  if (dns.error) return <Banner tone="error">{dns.error}</Banner>
  if (!form) return <Spinner />
  return (
    <div className="max-w-[720px]">
      <PageHeader title="DNS" subtitle="Whether this agent answers DNS, on which addresses, and for which clients. Applied at once when you save." />
      {error && <Banner tone="error" className="mb-5">{error}</Banner>}
      <form onSubmit={submit} className="grid gap-4">
        <Card>
          <Switch
            label="Serve DNS"
            description="Off: the agent answers no DNS at all; sites are still served."
            checked={form.enabled}
            onChange={(enabled) => setForm((f) => f && { ...f, enabled })}
          />
        </Card>
        <Card>
          <ListField
            label="Listen addresses"
            values={form.listen}
            onChange={(listen) => setForm((f) => f && { ...f, listen })}
            placeholder="e.g. 10.0.50.63"
            validate={isCIDR}
            empty="The agent's address."
            help="Addresses DNS is served on, UDP and TCP port 53."
          />
          <ListField
            label="Allowed clients"
            values={form.allow}
            onChange={(allow) => setForm((f) => f && { ...f, allow })}
            placeholder="e.g. 10.0.50.0/24"
            validate={isCIDR}
            empty="Nobody: every query is refused."
            help="Clients (address or CIDR) that may query. Others are refused."
          />
        </Card>
        <Card>
          <div className="max-w-[18rem]">
            <Field
              label="Queries a second per client"
              type="number"
              value={form.rate_limit === 0 ? '' : String(form.rate_limit)}
              onChange={(v) => setForm((f) => f && { ...f, rate_limit: Math.max(0, Math.floor(Number(v) || 0)) })}
              help="Past it, REFUSED, with a burst of twice that. Empty: no limit. Raise it for an agent that forwards a whole zone here."
            />
          </div>
        </Card>
        <div className="flex justify-end gap-2">
          <TextButton to="/settings">Cancel</TextButton>
          <FilledButton type="submit" disabled={busy}>
            {busy ? 'Applying…' : 'Save and apply'}
          </FilledButton>
        </div>
      </form>
    </div>
  )
}

const blankServer: ServerInput = { name: '', upstreams: [{ proto: 'udp', addr: '' }], names: [], except: [], reject: [], no_fallback: false, position: 0 }

/** An upstream's address as host and port; the port is '' when unset. */
function splitAddr(addr: string): { host: string; port: string } {
  const v6 = /^\[(.*)\](?::(\d*))?$/.exec(addr)
  if (v6) return { host: v6[1]!, port: v6[2] ?? '' }
  const i = addr.lastIndexOf(':')
  if (i > 0 && addr.indexOf(':') === i) return { host: addr.slice(0, i), port: addr.slice(i + 1) }
  return { host: addr, port: '' }
}

function joinAddr(host: string, port: string): string {
  const h = host.trim()
  const p = port.trim()
  if (p === '') return h
  return h.includes(':') ? `[${h}]:${p}` : `${h}:${p}`
}

const defaultPort = (proto: string) => (proto === 'tls' ? '853' : '53')

function UpstreamsField({ value, onChange }: { value: Upstream[]; onChange: (v: Upstream[]) => void }) {
  const set = (i: number, u: Partial<Upstream>) => onChange(value.map((x, j) => (j === i ? { ...x, ...u } : x)))
  return (
    <div>
      <div className="grid gap-3">
        {value.map((u, i) => {
          const { host, port } = splitAddr(u.addr)
          const proto = (u.proto || 'udp') as 'udp' | 'tcp' | 'tls'
          return (
            <div key={i} className="rounded-[var(--radius-md3-l)] bg-surface-lowest p-3 pb-0">
              <div className="grid grid-cols-[8rem_minmax(0,1fr)_7rem_auto] items-start gap-3 max-sm:grid-cols-[minmax(0,1fr)_6rem_auto]">
                <span className="max-sm:col-span-3">
                  <SelectField
                    label="Protocol"
                    value={proto}
                    onChange={(p) => set(i, { proto: p, server_name: p === 'tls' ? u.server_name : '' })}
                    options={[
                      { id: 'udp', label: 'UDP' },
                      { id: 'tcp', label: 'TCP' },
                      { id: 'tls', label: 'DNS over TLS' },
                    ]}
                  />
                </span>
                <Field label="Address" value={host} onChange={(h) => set(i, { addr: joinAddr(h, port) })} mono required />
                <Field
                  label="Port"
                  value={port}
                  onChange={(p) => set(i, { addr: joinAddr(host, p.replace(/\D/g, '')) })}
                  mono
                  help={port === '' ? `Default ${defaultPort(proto)}` : undefined}
                />
                <span className="pt-2">
                  <IconButton icon="delete" label="Remove this upstream" tone="error" onClick={() => onChange(value.filter((_, j) => j !== i))} />
                </span>
              </div>
              {proto === 'tls' && (
                <Field
                  label="TLS server name"
                  value={u.server_name ?? ''}
                  onChange={(server_name) => set(i, { server_name })}
                  mono
                  help="The name its certificate is checked against, e.g. cloudflare-dns.com."
                />
              )}
            </div>
          )
        })}
      </div>
      <div className="mt-3">
        <TonalButton icon="add" onClick={() => onChange([...value, { proto: 'udp', addr: '' }])}>
          Add an address
        </TonalButton>
      </div>
    </div>
  )
}

export const isCIDR = (v: string) => {
  const m = /^([0-9a-fA-F:.]+)(?:\/(\d{1,3}))?$/.exec(v)
  if (!m) return 'Not an address or a CIDR, e.g. 192.168.1.0/24.'
  return ''
}
const isName = (v: string) => (/^(\*\.)?[a-z0-9-]+(\.[a-z0-9-]+)+\.?$/i.test(v) ? '' : 'Not a domain name, e.g. insia.net.')

/** /dns/servers/<name> and /dns/servers/new */
export function ServerPage({ name }: { name: string }) {
  const creating = name === 'new'
  const { query } = useLocation()
  const { data, error: loadError, loading, stale } = useDNS()
  const existing = data?.servers.find((x) => x.name === name)
  const [form, setForm] = useState<ServerInput>(() => ({ ...blankServer, name: creating ? (query.get('name') ?? '') : '' }))
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const snack = useSnack()
  const confirm = useConfirm()
  // The form starts from the server once, not on every live refresh, so
  // what is being typed is never overwritten.
  const [seeded, setSeeded] = useState(false)
  useEffect(() => {
    if (existing && !stale && !seeded) {
      const { id: _id, ...rest } = existing
      setForm(rest)
      setSeeded(true)
    }
  }, [existing, stale, seeded])

  const set = <K extends keyof ServerInput>(k: K) => (v: ServerInput[K]) => setForm((f) => ({ ...f, [k]: v }))
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    const clean = { ...form, upstreams: form.upstreams.filter((u) => u.addr.trim() !== '') }
    try {
      const saved = existing ? await api.updateServer(existing.id, clean) : await api.createServer(clean)
      snack(`Saved and applied: ${saved?.name ?? clean.name}.`)
      setSeeded(false)
      navigate(dnsHref('servers', saved?.name ?? clean.name))
    } catch (err) {
      setError(errText(err))
      window.scrollTo({ top: 0, behavior: 'smooth' })
    } finally {
      setBusy(false)
    }
  }

  if (loadError) return <Banner tone="error">{loadError}</Banner>
  if (loading && !data) return <Spinner />
  if (!creating && !existing) return <Empty>No server is called {name}.</Empty>
  const isDefault = form.names.length === 0

  return (
    <div className="max-w-[860px]">
      <PageHeader
        title={creating ? 'New server' : existing!.name}
        subtitle={isDefault ? 'Used for every name no other server is filtered for.' : `Used only for ${form.names.join(', ')}.`}
        actions={
          existing && (
            <>
              <TonalButton icon="search" to={dnsSearchHref(existing.names[0] ?? '', `server:${existing.id}`)}>
                Ask {existing.name}
              </TonalButton>
              <IconButton
                icon="delete"
                label="Remove this server"
                tone="error"
                onClick={() =>
                  confirm.ask({
                    title: 'Remove this server?',
                    body: (
                      <p className="m-0">
                        The names <strong className="text-on-surface">{existing.name}</strong> answers go to the default servers, at once.
                      </p>
                    ),
                    action: 'Remove',
                    run: async () => {
                      await api.deleteServer(existing.id)
                      snack(`Removed ${existing.name}.`)
                      navigate('/dns')
                    },
                  })
                }
              />
            </>
          )
        }
      />
      {error && <Banner tone="error" className="mb-5">{error}</Banner>}
      <form onSubmit={submit} className="grid gap-4">
        <Card>
          <CardTitle description="A name to find it by in this interface, the logs and the lookups, and the addresses the agent queries, in order.">
            Server
          </CardTitle>
          <Field label="Name" value={form.name} onChange={set('name')} required autoFocus={creating} help="e.g. Cloudflare, Quad9, ZEETIM-DNS." />
          <UpstreamsField value={form.upstreams} onChange={set('upstreams')} />
        </Card>
        <Card>
          <CardTitle description="Optional. Without any, this server is used for every name, unless a server with a matching domain filter takes it.">
            Domain filter
          </CardTitle>
          <ListField
            label="Use this server only for"
            values={form.names}
            onChange={set('names')}
            placeholder="e.g. insia.net"
            validate={isName}
            empty="Every name."
            help="Each domain covers itself and every name under it."
          />
          {!isDefault && (
            <Switch
              label="Never fall back to the other servers"
              description="When this server fails, answer SERVFAIL: these domains never leave for the internet."
              checked={form.no_fallback}
              onChange={set('no_fallback')}
            />
          )}
        </Card>
        <Card>
          <CardTitle description="Optional. Names this server is never asked about: they go to the next server whose filters match.">Exclusion filter</CardTitle>
          <ListField
            label="Never use this server for"
            values={form.except}
            onChange={set('except')}
            placeholder="e.g. hermes.insia.net"
            validate={isName}
            empty="No exclusion."
            help="Each name covers itself and every name under it."
          />
        </Card>
        <Card>
          <CardTitle description="Optional. An answer containing an address in these ranges is discarded, and the server counts as having failed.">
            Response filter
          </CardTitle>
          <ListField
            label="Reject answers in"
            values={form.reject}
            onChange={set('reject')}
            placeholder="e.g. 192.168.1.0/24"
            validate={isCIDR}
            empty="Every answer is accepted."
            help="An address or a CIDR range, IPv4 or IPv6, e.g. a public server must not answer with a private address."
          />
        </Card>
        <div className="flex justify-end gap-2">
          <TextButton to="/dns">Cancel</TextButton>
          <FilledButton type="submit" disabled={busy}>
            {busy ? 'Applying…' : 'Save and apply'}
          </FilledButton>
        </div>
      </form>
      {confirm.node}
    </div>
  )
}

/**
 * /dns/sites: the built-in internal DNS. Every site's name is answered with
 * this agent's address; it follows the Sites list. What can be set here is
 * the domains sites are named under, and what happens to other names in
 * them.
 */
export function SitesDNSPage() {
  const { data, error: loadError, loading } = useDNS()

  if (loadError) return <Banner tone="error">{loadError}</Banner>
  if (loading && !data) return <Spinner />
  if (!data) return null
  const names = data.zones.flatMap((z) => z.names).sort((a, b) => a.name.localeCompare(b.name))

  return (
    <div className="flex min-h-0 max-w-[960px] flex-1 flex-col gap-6">
      <PageHeader
        title="Sites"
        subtitle="Built in: each site's name is answered with this agent's address. It follows the Sites list, and can't be edited here."
        actions={
          <TonalButton icon="add" to="/sites/new">
            Add a site
          </TonalButton>
        }
      />
      <section className="flex min-h-0 flex-1 flex-col">
        <SectionTitle aside={<Chip>{names.length}</Chip>}>Names</SectionTitle>
        {names.length === 0 ? (
          <Empty>No sites yet.</Empty>
        ) : (
          <Scroll>
          <List>
            {names.map((n) => (
              <ListRow
                key={n.name + n.type}
                icon="globe"
                tone="primary"
                title={n.name}
                to={siteHref(n.name)}
                sub={
                  <span className="font-mono text-[13px]">
                    {n.type} {n.value}
                  </span>
                }
                actions={<IconButton icon="search" label={`Look up ${n.name}`} to={dnsSearchHref(n.name)} />}
              />
            ))}
          </List>
          </Scroll>
        )}
      </section>
    </div>
  )
}

function RenameDialog({ group, onClose }: { group: RecordGroup; onClose: () => void }) {
  const [name, setName] = useState(group.name)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const snack = useSnack()
  const save = async () => {
    const n = name.trim()
    if (n === '' || n === group.name) return onClose()
    setBusy(true)
    setError('')
    try {
      const g = await api.updateGroup(group.id, n)
      snack(`Renamed to ${g?.name ?? n}.`)
      navigate(dnsHref('groups', g?.name ?? n))
    } catch (e) {
      setError(errText(e))
      setBusy(false)
    }
  }
  return (
    <Dialog
      title="Rename the group"
      onClose={onClose}
      actions={
        <>
          <TextButton onClick={onClose}>Cancel</TextButton>
          <FilledButton disabled={busy || name.trim() === ''} onClick={() => void save()}>
            Rename
          </FilledButton>
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault()
          void save()
        }}
      >
        {error && <Banner tone="error" className="mb-4">{error}</Banner>}
        <Field label="Name" value={name} onChange={setName} autoFocus required />
      </form>
    </Dialog>
  )
}

/** /dns/groups/<name> and /dns/groups/new */
export function GroupPage({ name }: { name: string }) {
  const creating = name === 'new'
  const { data, error: loadError, loading } = useDNS()
  const group = data?.groups.find((g) => g.name === name)
  const [error] = useState('')
  const [record, setRecord] = useState<DNSRecord | 'new' | null>(null)
  const [renaming, setRenaming] = useState(false)
  const snack = useSnack()
  const confirm = useConfirm()

  if (loadError) return <Banner tone="error">{loadError}</Banner>
  if (loading && !data) return <Spinner />
  if (!creating && !group) return <Empty>No record group is called {name}.</Empty>
  const full = (id: number) => data?.records.find((r) => r.id === id) ?? null

  return (
    <div className="flex min-h-0 max-w-[960px] flex-1 flex-col gap-6">
      <PageHeader
        title={creating ? 'New record group' : group!.name}
        subtitle="Static records, answered by this agent for their exact names before any upstream server is asked."
        actions={
          group && (
            <>
            <IconButton icon="edit" label="Rename this group" onClick={() => setRenaming(true)} />
            <IconButton
              icon="delete"
              label="Remove this group"
              tone="error"
              onClick={() =>
                confirm.ask({
                  title: 'Remove this group?',
                  body: (
                    <p className="m-0">
                      Its {group.records.length} record{group.records.length === 1 ? '' : 's'} are removed with it, at once: those names go back
                      to the upstream servers.
                    </p>
                  ),
                  action: 'Remove',
                  run: async () => {
                    await api.deleteGroup(group.id)
                    snack(`Removed ${group.name}.`)
                    navigate('/dns')
                  },
                })
              }
            />
            </>
          )
        }
      />
      {error && <Banner tone="error">{error}</Banner>}
      {group && (
        <section className="flex min-h-0 flex-1 flex-col">
          <SectionTitle
            aside={
              <TextButton icon="add" onClick={() => setRecord('new')}>
                Add a record
              </TextButton>
            }
          >
            Records
          </SectionTitle>
          {group.records.length === 0 ? (
            <Empty action={<FilledButton icon="add" onClick={() => setRecord('new')}>Add a record</FilledButton>}>No records in this group yet.</Empty>
          ) : (
            <Scroll>
            <List>
              {group.records.map((r) => (
                <ListRow
                  key={r.id}
                  icon="dns"
                  tone="ok"
                  title={r.name}
                  sub={
                    <span className="font-mono text-[13px]">
                      {r.type} {r.value}
                    </span>
                  }
                  actions={
                    <>
                      <IconButton icon="search" label={`Look up ${r.name}`} to={dnsSearchHref(r.name)} />
                      <IconButton icon="edit" label={`Edit ${r.name}`} onClick={() => setRecord(full(r.id))} />
                      <IconButton
                        icon="delete"
                        label={`Remove ${r.name}`}
                        tone="error"
                        onClick={() =>
                          confirm.ask({
                            title: 'Remove this record?',
                            body: (
                              <p className="m-0">
                                <strong className="text-on-surface">{r.name}</strong> goes back to the upstream servers, at once.
                              </p>
                            ),
                            action: 'Remove',
                            run: async () => {
                              await api.deleteRecord(r.id)
                              snack(`Removed ${r.name}.`)
                            },
                          })
                        }
                      />
                    </>
                  }
                />
              ))}
            </List>
            </Scroll>
          )}
        </section>
      )}
      {confirm.node}
      {renaming && group && <RenameDialog group={group} onClose={() => setRenaming(false)} />}
      {record !== null && group && data && (
        <RecordDialog record={record === 'new' ? null : record} groups={data.groups} group={group.id} onClose={() => setRecord(null)} />
      )}
    </div>
  )
}


const resultLabel: Record<string, string> = {
  local: 'answered by this agent',
  forwarded: 'forwarded',
  cached: 'from the cache',
  upstream: 'from the default servers',
  nxdomain: 'no such name',
}

/**
 * The server the agent sends a name to: the most specific domain match not
 * excepted, else the first default server.
 */
function routeOf(name: string, servers: DNSServer[]): DNSServer | undefined {
  let best: DNSServer | undefined
  let depth = -1
  for (const x of servers) {
    if (x.except.some((n) => under(name, n))) continue
    for (const n of x.names)
      if (under(name, n) && n.length > depth) {
        best = x
        depth = n.length
      }
  }
  return best ?? [...servers].filter((x) => x.names.length === 0).sort((a, b) => a.position - b.position)[0]
}

/** Where an answer came from, as a page to open when there is one. */
function sourceOf(a: Answer, d: ReturnType<typeof useDNS>['data']): { label: string; href?: string } {
  if (a.server) return { label: a.server, href: dnsHref('servers', a.server) }
  if (a.result !== 'local') return { label: resultLabel[a.result] ?? a.result }
  const n = a.name.replace(/\.$/, '').toLowerCase()
  const g = d?.groups.find((x) => x.records.some((r) => r.name === n))
  if (g) return { label: g.name, href: dnsHref('groups', g.name) }
  if (d?.zones.some((z) => z.names.some((x) => x.name === n))) return { label: 'Sites', href: siteHref(n) }
  return { label: 'this agent' }
}

function AnswerCard({ answer, source }: { answer: Answer; source: { label: string; href?: string } }) {
  return (
    <Card className="bg-surface-container">
      <div className="mb-2 flex flex-wrap items-center gap-1.5">
        <span className="mr-2 font-mono text-on-surface">
          {answer.name} {answer.type}
        </span>
        <Chip tone={answer.rcode === 'NOERROR' && !answer.rejected ? 'ok' : 'bad'}>{answer.rcode}</Chip>
        {answer.rejected && (
          <Chip tone="bad" title="An address in the answer is in this server's reject list: the agent would take it as a failure">
            rejected
          </Chip>
        )}
        {answer.result === 'cached' && <Chip>from the cache</Chip>}
        {source.href ? (
          <Link
            to={source.href}
            title={`Open ${source.label}`}
            className="state-layer inline-flex h-7 items-center gap-1.5 rounded-[var(--radius-md3-s)] bg-primary-container px-2.5 text-[13px] font-medium text-on-primary-container no-underline"
          >
            answered by {source.label}
            <Icon name="chevron" className="size-4" />
          </Link>
        ) : (
          <Chip>{source.label}</Chip>
        )}
        <span className="ml-auto text-xs">{answer.took_ms} ms</span>
      </div>
      {answer.values.length === 0 ? (
        <p className="m-0">No {answer.type} record.</p>
      ) : (
        <ul className="m-0 grid list-none gap-1 p-0">
          {answer.values.map((v) => (
            <li key={v} className="font-mono break-all text-on-surface">
              {v}
            </li>
          ))}
        </ul>
      )}
    </Card>
  )
}
