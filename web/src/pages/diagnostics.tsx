import { useEffect, useState, type ReactNode } from 'react'
import { api, type Diagnostics } from '../api'
import { Banner, Card, CardTitle, Chip, PageHeader, Spinner, TonalButton, useLive, useLoad, useSnack } from '../kit'
import { TOPICS } from '../live'

/*
 * Diagnostics, after claudication's: not what the agent serves (every other
 * page says that) but how its machinery is doing. The agent process and the
 * configuration it runs, its resolver (what it answered, which servers
 * failed, what it keeps), its request log, the checks, and this UI with its
 * live stream: what to look at when DNS is slow, a page is late, or memory
 * climbs.
 *
 * Read again on every topic and every few seconds, since process figures
 * change without a topic saying so.
 */

const POLL_MS = 5000

const bytes = (n: number) =>
  n >= 1 << 30 ? `${(n / (1 << 30)).toFixed(1)} GiB` : n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MiB` : `${Math.round(n / 1024)} KiB`

const count = (n: number) => (n >= 1e6 ? `${(n / 1e6).toFixed(1)}M` : n >= 1e4 ? `${(n / 1e3).toFixed(1)}k` : n.toLocaleString())

function since(iso: string | undefined): string {
  if (!iso) return 'never'
  const s = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000)
  if (s < 60) return `${Math.floor(s)}s`
  if (s < 3600) return `${Math.floor(s / 60)}m`
  if (s < 86400) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
  return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`
}

function Stat({ label, value, hint }: { label: string; value: ReactNode; hint?: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5 rounded-[var(--radius-md3-l)] bg-surface-lowest px-4 py-3">
      <span className="text-xs font-medium tracking-wide text-on-surface-variant uppercase">{label}</span>
      <span className="text-2xl leading-8 text-on-surface tabular-nums">{value}</span>
      {hint !== undefined && <span className="truncate text-xs text-on-surface-variant">{hint}</span>}
    </div>
  )
}

function Stats({ children }: { children: ReactNode }) {
  return <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">{children}</div>
}

/** One bar a row: a label, its share of the whole, and the figure. */
function Bars({ rows, tone }: { rows: { key: string; label: string; value: number; bad?: boolean }[]; tone?: string }) {
  const total = rows.reduce((n, r) => n + r.value, 0)
  return (
    <ul className="m-0 grid list-none gap-1.5 p-0">
      {rows.map((r) => (
        <li key={r.key} className="grid grid-cols-[9rem_minmax(0,1fr)_4.5rem] items-center gap-3 text-sm">
          <span className={`truncate ${r.bad ? 'text-error' : 'text-on-surface'}`}>{r.label}</span>
          <span className="h-2 overflow-hidden rounded-full bg-surface-highest">
            <span
              className={`block h-full rounded-full ${r.bad ? 'bg-error' : (tone ?? 'bg-primary')}`}
              style={{ width: `${total === 0 ? 0 : Math.max(2, (r.value / total) * 100)}%` }}
            />
          </span>
          <span className="text-right text-on-surface-variant tabular-nums">{count(r.value)}</span>
        </li>
      ))}
    </ul>
  )
}

const RESULTS: Record<string, { label: string; bad?: boolean }> = {
  local: { label: 'Answered here' },
  forwarded: { label: 'Forwarded' },
  cache: { label: 'From the cache' },
  nxdomain: { label: 'No such name' },
  nodata: { label: 'No such record' },
  servfail: { label: 'Every server failed', bad: true },
  refused: { label: 'Refused', bad: true },
  ratelimit: { label: 'Rate limited', bad: true },
  formerr: { label: 'Malformed', bad: true },
  rejected: { label: 'Answer rejected', bad: true },
}

function ApplyButton() {
  const snack = useSnack()
  const [busy, setBusy] = useState(false)
  return (
    <TonalButton
      icon="forward"
      disabled={busy}
      onClick={async () => {
        setBusy(true)
        try {
          await api.apply()
          snack('Configuration applied.')
        } catch (e) {
          snack(e instanceof Error ? e.message : String(e), 'error')
        } finally {
          setBusy(false)
        }
      }}
    >
      Apply again
    </TonalButton>
  )
}

function CheckNow({ running }: { running: boolean }) {
  const [busy, setBusy] = useState(false)
  return (
    <TonalButton
      icon="refresh"
      disabled={busy || running}
      onClick={async () => {
        setBusy(true)
        try {
          await api.overview(true)
        } finally {
          setBusy(false)
        }
      }}
    >
      {busy || running ? 'Checking…' : 'Check now'}
    </TonalButton>
  )
}

/** /settings/diagnostics */
export function DiagnosticsPage() {
  const live = useLive()
  const { data, error, loading, reload } = useLoad<Diagnostics>(() => api.diagnostics(), [], TOPICS)
  useEffect(() => {
    const t = window.setInterval(reload, POLL_MS)
    return () => window.clearInterval(t)
  }, [reload])
  // A stream opening or dropping changes no topic: read again so its count moves.
  useEffect(() => reload(), [live, reload])

  if (loading && !data) return <Spinner />
  if (!data) return <Banner tone="error">{error || 'The diagnostics can\'t be read.'}</Banner>
  const a = data.agent
  const dns = a?.dns
  const results = (dns?.results ?? []).filter((r) => r.value > 0)
  const asked = results.reduce((n, r) => n + r.value, 0)
  const answered = results.filter((r) => r.key === 'cache' || r.key === 'forwarded').reduce((n, r) => n + r.value, 0)
  const cached = results.find((r) => r.key === 'cache')?.value ?? 0
  const failed = results.filter((r) => RESULTS[r.key]?.bad).reduce((n, r) => n + r.value, 0)
  const c = data.checks

  return (
    <div className="grid gap-4">
      <PageHeader title="Diagnostics" subtitle="How the agent's machinery is doing: its process, its resolver, its request log, the checks, and this UI." />
      {error && <Banner tone="error">{error}</Banner>}

      <Card>
        <CardTitle
          description="The Caddy process that serves the sites and answers DNS."
          aside={
            data.applied === false ? (
              <ApplyButton />
            ) : data.applied ? (
              <Chip tone="ok">runs the saved configuration</Chip>
            ) : undefined
          }
        >
          Agent
        </CardTitle>
        {data.applied === false && (
          <Banner tone="warn" className="mb-4">
            The agent runs another configuration than the one saved here: apply it again.
          </Banner>
        )}
        {a ? (
          <Stats>
            <Stat label="Up for" value={since(a.started)} hint={`since ${new Date(a.started).toLocaleString()}`} />
            <Stat label="Memory" value={bytes(a.heap_bytes)} hint={`${bytes(a.sys_bytes)} from the system`} />
            <Stat label="Goroutines" value={count(a.goroutines)} hint={`${count(a.gc_runs)} garbage collections`} />
            <Stat label="Go" value={<span className="font-mono text-lg">{a.go_version.replace(/^go/, '')}</span>} />
          </Stats>
        ) : (
          <Banner tone="error">The agent doesn't answer: {data.agent_error ?? 'unknown error'}</Banner>
        )}
      </Card>

      {a && (
        <Card>
          <CardTitle description="Every query since the agent started, by how it was answered.">DNS resolver</CardTitle>
          {!dns ? (
            <p className="m-0 text-sm">This agent serves no DNS.</p>
          ) : (
            <div className="grid gap-5">
              <Stats>
                <Stat label="Queries" value={count(asked)} />
                <Stat label="Cache hits" value={answered === 0 ? '–' : `${Math.round((cached / answered) * 100)}%`} hint="forwarded to a default server; servers for named domains are never cached" />
                <Stat label="In the cache" value={count(dns.cache_entries)} hint="answers kept" />
                <Stat label="Failed" value={count(failed)} hint={asked === 0 ? undefined : `${((failed / asked) * 100).toFixed(1)}% of queries`} />
              </Stats>
              {results.length > 0 && (
                <Bars rows={results.map((r) => ({ key: r.key, label: RESULTS[r.key]?.label ?? r.key, value: r.value, bad: RESULTS[r.key]?.bad }))} />
              )}
              <div>
                <h4 className="m-0 mb-2 text-sm font-medium text-on-surface">Upstream failures</h4>
                {(dns.upstream_failures ?? []).length === 0 ? (
                  <p className="m-0 text-sm">None: every server asked has answered.</p>
                ) : (
                  <Bars tone="bg-error" rows={(dns.upstream_failures ?? []).map((f) => ({ key: f.key, label: f.key, value: f.value, bad: true }))} />
                )}
              </div>
            </div>
          )}
        </Card>
      )}

      {a && (
        <Card>
          <CardTitle description="The recent requests and queries the Requests page shows, kept in the agent's memory.">Request log</CardTitle>
          <div className="grid gap-3">
            <Stats>
              <Stat label="Kept" value={count(a.log.held)} hint={`of ${count(a.log.capacity)}`} />
              <Stat label="Recorded" value={count(a.log.total)} hint="since the agent started" />
              <Stat label="Goes back" value={a.log.oldest ? since(a.log.oldest) : '–'} hint={a.log.oldest ? new Date(a.log.oldest).toLocaleString() : 'nothing yet'} />
              <Stat label="Full" value={`${Math.round((a.log.held / Math.max(1, a.log.capacity)) * 100)}%`} hint={a.log.held >= a.log.capacity ? 'the oldest go first' : undefined} />
            </Stats>
          </div>
        </Card>
      )}

      <Card>
        <CardTitle description="The UI checks the agent every 30 seconds, and after every change: its configuration, each site and each DNS server." aside={<CheckNow running={c.running} />}>
          Checks
        </CardTitle>
        {c.error && <Banner tone="error" className="mb-4">{c.error}</Banner>}
        <Stats>
          <Stat label="Last run" value={c.at ? `${since(c.at)} ago` : c.running ? 'running' : 'never'} hint={c.at ? new Date(c.at).toLocaleTimeString() : undefined} />
          <Stat label="Took" value={`${(c.took_ms / 1000).toFixed(1)} s`} hint={c.took_ms > 5000 ? 'a server or upstream is slow to answer' : undefined} />
          <Stat label="Passing" value={count(c.ok)} />
          <Stat label="Failing" value={<span className={c.failing > 0 ? 'text-error' : ''}>{count(c.failing)}</span>} hint={c.failing > 0 ? 'in the notifications' : undefined} />
        </Stats>
      </Card>

      <Card>
        <CardTitle description="This web UI's own process, and how changes reach the open tabs.">Web UI</CardTitle>
        <div className="grid gap-5">
          <Stats>
            <Stat label="Up for" value={since(data.ui.started)} />
            <Stat label="Memory" value={bytes(data.ui.heap_bytes)} hint={`${bytes(data.ui.sys_bytes)} from the system`} />
            <Stat label="Sessions" value={count(data.sessions)} hint="signed in" />
            <Stat label="Live tabs" value={count(data.live.streams)} hint={live ? 'this one included' : 'this one is not connected'} />
          </Stats>
          <table className="w-full border-collapse text-sm">
            <thead>
              <tr className="text-left text-xs text-on-surface-variant">
                <th className="py-1.5 font-medium">Topic</th>
                <th className="py-1.5 text-right font-medium">Changes</th>
                <th className="py-1.5 text-right font-medium">Notices sent</th>
                <th className="py-1.5 text-right font-medium">Tabs following</th>
              </tr>
            </thead>
            <tbody>
              {data.live.topics.map((t) => (
                <tr key={t.topic} className="border-t border-outline-variant">
                  <td className="py-1.5 font-mono text-on-surface">{t.topic}</td>
                  <td className="py-1.5 text-right tabular-nums">{count(t.changes)}</td>
                  <td className="py-1.5 text-right tabular-nums">{count(t.notices)}</td>
                  <td className="py-1.5 text-right tabular-nums">{t.streams}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="m-0 text-xs">
            ozone {data.ui.go_version.replace(/^go/, 'Go ')} · {count(data.ui.goroutines)} goroutines
          </p>
        </div>
      </Card>
    </div>
  )
}
