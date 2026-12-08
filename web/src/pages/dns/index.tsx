import { useEffect, useMemo, useState } from 'react'
import { api, type Answer, type DNSServer, type Upstream } from '../../api'
import { Icon } from '../../icons'
import {
  Banner,
  Card,
  Chip,
  Empty,
  Field,
  FilledButton,
  FilterChips,
  FormDialog,
  List,
  ListRow,
  PageHeader,
  Scroll,
  SearchField,
  SectionTitle,
  Spinner,
  TonalButton,
  errText,
  plural,
  useAction,
  useSnack,
} from '../../kit'
import { dnsHref } from '../../route'
import { Link, navigate, siteHref, useLocation } from '../../router'
import { useDNS, type DNSData } from './use-dns'

/*
 * DNS, like the sites: a list of servers, each named (Cloudflare, Quad9,
 * ZEETIM-DNS) with the names it answers, those it doesn't, and the answers
 * it may not give. The agent's own names, its sites' and its groups of
 * static records, are listed the same way. Every one of them is edited here.
 */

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

/** The first few of a list, and how many more. */
const firstFew = (names: string[]) => names.slice(0, 3).join(', ') + (names.length > 3 ? ` and ${names.length - 3} more` : '')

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
            <FilterChips label="Search in" options={scopes} value={scope} onChange={setScope} />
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
                        ? `Each site's name, answered with this agent's address · ${plural(siteNames.length, 'name')}`
                        : firstFew(sitesHit)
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
                      sub={recs.length === 0 ? 'No records yet' : firstFew(recs.map((r) => r.name))}
                      chips={<Chip>{plural(g.records.length, 'record')}</Chip>}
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
 * its page to fill in the rest; a record group is created at once.
 */
function AddDialog({ what, onClose }: { what: 'internal' | 'server'; onClose: () => void }) {
  const [name, setName] = useState('')
  const { run, busy, error } = useAction()
  const snack = useSnack()
  const go = () => {
    const n = name.trim()
    if (n === '') return
    if (what === 'server') return navigate(`${dnsHref('servers', 'new')}?name=${encodeURIComponent(n)}`)
    void run(async () => {
      const g = await api.createGroup(n)
      snack(`Created ${g?.name ?? n}.`)
      navigate(dnsHref('groups', g?.name ?? n))
    })
  }
  return (
    <FormDialog
      title={what === 'server' ? 'Add an upstream server' : 'Add a record group'}
      onClose={onClose}
      onSubmit={go}
      error={error}
      submit={what === 'server' ? 'Continue' : busy ? 'Creating…' : 'Create'}
      disabled={busy || name.trim() === ''}
    >
      <Field
        label="Name"
        value={name}
        onChange={setName}
        autoFocus
        required
        help={what === 'server' ? 'e.g. Cloudflare, Quad9, ZEETIM-DNS. Its addresses and filters come next.' : 'e.g. Zeetim overrides, Lab machines.'}
      />
    </FormDialog>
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
function sourceOf(a: Answer, d: DNSData): { label: string; href?: string } {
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
          <Chip tone="accent" to={source.href} title={`Open ${source.label}`}>
            answered by {source.label}
          </Chip>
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
