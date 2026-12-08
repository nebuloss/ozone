import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, type LogEntry } from '../api'
import { Icon } from '../icons'
import { Banner, Chip, Dialog, Empty, PageHeader, SearchField, SectionTitle, Segmented, Spinner, TextButton, TonalButton, useLive, useOnChange } from '../kit'
import { READS } from '../live'
import { Link, siteHref } from '../router'

/*
 * The agent's requests and DNS queries, as they happen: claudication's
 * request log, fed by the same notices. The agent keeps the last 5000 in
 * memory; this shows the newest, follows new ones while it is not paused,
 * and narrows by clicking a value in a row.
 */

/** Rows kept on screen; the oldest go first. */
const KEEP = 2000

type Kind = 'all' | 'http' | 'dns'
type Outcome = 'all' | 'errors'
type Narrow = { field: 'client' | 'host' | 'status'; value: string }

type Tone = 'ok' | 'warn' | 'bad' | 'plain'

function toneOf(e: LogEntry): Tone {
  if (e.kind === 'dns') {
    if (e.result === 'servfail' || e.result === 'formerr') return 'bad'
    if (e.result === 'refused' || e.result === 'ratelimit' || e.result === 'nxdomain') return 'warn'
    return 'ok'
  }
  const s = e.status ?? 0
  if (s === 0 || s >= 500 || e.error) return 'bad'
  if (s >= 400) return 'warn'
  if (s >= 300) return 'plain'
  return 'ok'
}

const statusOf = (e: LogEntry) => (e.kind === 'dns' ? (e.result ?? e.rcode ?? '') : String(e.status ?? 'failed'))

function stamp(iso: string) {
  const d = new Date(iso)
  const today = new Date().toDateString() === d.toDateString()
  const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
  return today ? time : `${d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })} ${time}`
}

function millis(ms: number) {
  if (ms < 1) return '<1ms'
  return ms < 1000 ? `${Math.round(ms)}ms` : `${(ms / 1000).toFixed(1)}s`
}

function bytes(n: number | undefined) {
  if (n === undefined) return ''
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} kB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}

/** The log as rows, newest first, kept current by the live stream. */
function useLog(paused: boolean) {
  const [rows, setRows] = useState<LogEntry[] | null>(null)
  const [error, setError] = useState('')
  const [waiting, setWaiting] = useState(0)
  const state = useRef({ boot: '', last: 0 })
  const [updatedAt, setUpdatedAt] = useState(0)
  const [refreshing, setRefreshing] = useState(false)

  const reset = useCallback(async () => {
    const p = await api.logs()
    state.current = { boot: p.boot, last: p.last }
    setRows([...p.entries].reverse())
    setWaiting(0)
    setError('')
    setUpdatedAt(Date.now())
  }, [])

  useEffect(() => {
    reset().catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
  }, [reset])

  const poll = useCallback(async () => {
    if (rows === null) return
    setRefreshing(true)
    try {
      const p = await api.logs(state.current.last)
      setUpdatedAt(Date.now())
      if (p.boot !== state.current.boot) {
        // The agent restarted: its log started over.
        await reset()
        return
      }
      if (p.entries.length === 0) return
      state.current.last = p.last
      if (paused) {
        setWaiting((n) => n + p.entries.length)
        // Keep them: resuming shows them without another read.
      }
      setRows((old) => [...[...p.entries].reverse(), ...(old ?? [])].slice(0, KEEP))
      setError('')
    } catch {
      // Keep what is on screen; the next notice tries again.
    } finally {
      setRefreshing(false)
    }
  }, [rows, paused, reset])

  useOnChange(READS.logs, poll)
  return { rows, error, waiting, clearWaiting: () => setWaiting(0), updatedAt, refreshing }
}

/** When the list was last read, after claudication's freshness line. */
function Freshness({ updatedAt, refreshing, note }: { updatedAt: number; refreshing: boolean; note: string }) {
  const [, tick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => tick((n) => n + 1), 1000)
    return () => window.clearInterval(t)
  }, [])
  const ago = Math.max(0, Math.round((Date.now() - updatedAt) / 1000))
  const when = updatedAt === 0 ? '' : refreshing ? 'updating…' : ago < 2 ? 'updated just now' : ago < 120 ? `updated ${ago} s ago` : `updated ${Math.round(ago / 60)} min ago`
  return (
    <span className="text-sm whitespace-nowrap text-on-surface-variant" aria-live="polite">
      {[when, note].filter(Boolean).join(' · ')}
    </span>
  )
}

export function Logs({ host }: { host?: string }) {
  const [paused, setPaused] = useState(false)
  const { rows, error, waiting, clearWaiting, updatedAt, refreshing } = useLog(paused)
  // While paused, the rows on screen stay as they were: new ones are held.
  const [frozen, setFrozen] = useState<LogEntry[] | null>(null)
  const [kind, setKind] = useState<Kind>(host ? 'http' : 'all')
  const [outcome, setOutcome] = useState<Outcome>('all')
  const [narrow, setNarrow] = useState<Narrow[]>([])
  const [q, setQ] = useState('')
  const [open, setOpen] = useState<LogEntry | null>(null)
  const live = useLive()

  const pause = (p: boolean) => {
    setPaused(p)
    setFrozen(p ? rows : null)
    if (!p) clearWaiting()
  }

  const shown = useMemo(() => {
    const list = (paused ? frozen : rows) ?? []
    const needle = q.trim().toLowerCase()
    return list.filter(
      (e) =>
        (host === undefined || e.host === host) &&
        (kind === 'all' || e.kind === kind) &&
        (outcome === 'all' || toneOf(e) === 'bad' || toneOf(e) === 'warn') &&
        narrow.every((n) => (n.field === 'status' ? statusOf(e) === n.value : e[n.field] === n.value)) &&
        (needle === '' ||
          e.host.includes(needle) ||
          e.client.includes(needle) ||
          (e.uri ?? '').toLowerCase().includes(needle) ||
          (e.user_agent ?? '').toLowerCase().includes(needle)),
    )
  }, [rows, frozen, paused, host, kind, outcome, narrow, q])

  const add = (n: Narrow) =>
    setNarrow((list) => (list.some((x) => x.field === n.field && x.value === n.value) ? list : [...list.filter((x) => x.field !== n.field), n]))

  const lastMinute = useMemo(() => {
    const since = Date.now() - 60_000
    return shown.filter((e) => new Date(e.time).getTime() >= since).length
  }, [shown])

  return (
    <>
      <PageHeader
        title={host ? 'Requests' : 'Requests and queries'}
        subtitle={
          host
            ? `What clients asked ${host}, newest first, as it happens.`
            : 'Every HTTP request the agent proxies and every DNS query it answers, newest first, as it happens. The agent keeps the last 5000 in memory.'
        }
        actions={
          <>
            <Freshness updatedAt={updatedAt} refreshing={refreshing} note={paused ? 'paused' : live ? '' : 'reconnecting'} />
            <TonalButton icon={paused ? 'play' : 'pause'} onClick={() => pause(!paused)}>
              {paused ? (waiting > 0 ? `Resume (${waiting} new)` : 'Resume') : 'Pause'}
            </TonalButton>
          </>
        }
      />

      <div className="mb-4 flex flex-wrap items-center gap-3">
        <SearchField value={q} onChange={setQ} placeholder={host ? 'Search paths, clients, user agents' : 'Search names, paths, clients'} />
        {!host && (
          <Segmented
            label="Kind"
            value={kind}
            onChange={setKind}
            options={[
              { id: 'all', label: 'Everything', content: 'All' },
              { id: 'http', label: 'HTTP requests', content: 'HTTP' },
              { id: 'dns', label: 'DNS queries', content: 'DNS' },
            ]}
          />
        )}
        <Segmented
          label="Outcome"
          value={outcome}
          onChange={setOutcome}
          options={[
            { id: 'all', label: 'Every outcome', content: 'Any outcome' },
            { id: 'errors', label: 'Errors and refusals only', content: 'Problems' },
          ]}
        />
      </div>

      {narrow.length > 0 && (
        <div className="mb-4 flex flex-wrap items-center gap-2 text-sm">
          <span className="text-on-surface-variant">Narrowed to</span>
          {narrow.map((n) => (
            <button
              key={n.field}
              type="button"
              onClick={() => setNarrow((l) => l.filter((x) => x !== n))}
              title="Remove this filter"
              className="state-layer inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-[var(--radius-md3-s)] border border-outline bg-transparent px-2.5 text-xs font-medium text-on-surface-variant"
            >
              {n.field}: <span className="max-w-[26ch] truncate font-mono">{n.value}</span>
              <span className="text-base leading-none">&times;</span>
            </button>
          ))}
          <TextButton onClick={() => setNarrow([])}>Clear</TextButton>
        </div>
      )}

      {error && <Banner tone="error" className="mb-4">{error}</Banner>}
      {rows === null && !error && <Spinner label="Reading the log" />}
      {rows !== null &&
        (shown.length === 0 ? (
          <Empty>
            {(rows ?? []).length === 0
              ? 'Nothing logged since the agent started. Requests appear here the moment they are answered.'
              : 'Nothing matches. New requests that do appear as they arrive.'}
          </Empty>
        ) : (
          <>
            <div className="isolate min-h-[12rem] flex-1 overflow-auto rounded-[var(--radius-md3-l)] bg-surface-lowest ring-1 ring-outline-variant/60">
              <table className="w-full min-w-max border-collapse text-sm">
                <thead>
                  <tr>
                    {['Time', !host && 'Kind', 'Client', !host && 'Name', 'Request', 'Status', 'Duration', 'Size']
                      .filter((h): h is string => typeof h === 'string')
                      .map((h) => (
                        <th
                          key={h}
                          className="sticky top-0 z-10 bg-surface-container px-3 py-2.5 text-left text-[11px] font-semibold tracking-wider whitespace-nowrap text-on-surface-variant uppercase first:pl-5 last:pr-5"
                        >
                          {h}
                        </th>
                      ))}
                  </tr>
                </thead>
                <tbody>
                  {shown.map((e) => (
                    <Row key={e.seq} e={e} host={host} onOpen={() => setOpen(e)} onNarrow={add} />
                  ))}
                </tbody>
              </table>
            </div>
            <p className="mt-3 mb-0 text-xs text-on-surface-variant" aria-live="polite">
              {shown.length} shown · {lastMinute} in the last minute
            </p>
          </>
        ))}
      {open && <Detail e={open} onClose={() => setOpen(null)} />}
    </>
  )
}

function Cell({ children, className = '' }: { children: ReactNode; className?: string }) {
  return <td className={`px-3 py-2 align-middle first:pl-5 last:pr-5 ${className}`}>{children}</td>
}

/** A value that narrows the log to itself when clicked. */
function Pick({ onClick, title, children }: { onClick: () => void; title: string; children: ReactNode }) {
  return (
    <button
      type="button"
      title={title}
      onClick={(ev) => {
        ev.stopPropagation()
        onClick()
      }}
      className="state-layer max-w-full cursor-pointer truncate rounded-[var(--radius-md3-s)] border-0 bg-transparent p-0 text-left text-inherit hover:underline"
    >
      {children}
    </button>
  )
}

function StatusChip({ e }: { e: LogEntry }) {
  const tone = toneOf(e)
  return <Chip tone={tone === 'plain' ? 'plain' : tone}>{statusOf(e)}</Chip>
}

function Row({ e, host, onOpen, onNarrow }: { e: LogEntry; host?: string; onOpen: () => void; onNarrow: (n: Narrow) => void }) {
  return (
    <tr onClick={onOpen} className="state-layer cursor-pointer border-b border-outline-variant/50 last:border-0 hover:bg-surface-low">
      <Cell className="whitespace-nowrap text-on-surface-variant tabular-nums">
        <span title={e.time}>{stamp(e.time)}</span>
      </Cell>
      {!host && (
        <Cell>
          <span className={`inline-flex items-center gap-1.5 text-xs font-medium ${e.kind === 'dns' ? 'text-tertiary' : 'text-primary'}`}>
            <Icon name={e.kind === 'dns' ? 'dns' : 'globe'} className="size-4" />
            {e.kind === 'dns' ? 'DNS' : 'HTTP'}
          </span>
        </Cell>
      )}
      <Cell className="max-w-[11rem] font-mono text-xs text-on-surface-variant">
        <Pick title={`Only from ${e.client}`} onClick={() => onNarrow({ field: 'client', value: e.client })}>
          {e.client}
        </Pick>
      </Cell>
      {!host && (
        <Cell className="max-w-[16rem]">
          <Pick title={`Only ${e.host}`} onClick={() => onNarrow({ field: 'host', value: e.host })}>
            {e.host}
          </Pick>
        </Cell>
      )}
      <Cell className="max-w-[28rem]">
        {e.kind === 'dns' ? (
          <span className="flex min-w-0 items-center gap-2">
            <span className="font-mono text-xs font-medium">{e.qtype}</span>
            {e.server && <span className="truncate text-xs text-on-surface-variant">via {e.server}</span>}
          </span>
        ) : (
          <span className="flex min-w-0 items-center gap-2">
            <span className="shrink-0 font-mono text-xs font-medium">{e.method}</span>
            <span className="truncate font-mono text-xs text-on-surface-variant" title={e.uri}>
              {e.uri}
            </span>
          </span>
        )}
      </Cell>
      <Cell>
        <button
          type="button"
          title={`Only ${statusOf(e)}`}
          onClick={(ev) => {
            ev.stopPropagation()
            onNarrow({ field: 'status', value: statusOf(e) })
          }}
          className="cursor-pointer border-0 bg-transparent p-0"
        >
          <StatusChip e={e} />
        </button>
      </Cell>
      <Cell className={`whitespace-nowrap tabular-nums ${e.duration_ms >= 1000 ? 'text-warning' : ''}`}>{millis(e.duration_ms)}</Cell>
      <Cell className="whitespace-nowrap text-on-surface-variant tabular-nums">{e.kind === 'http' ? bytes(e.size) : ''}</Cell>
    </tr>
  )
}

function Detail({ e, onClose }: { e: LogEntry; onClose: () => void }) {
  const rows: [string, ReactNode][] = [
    ['Time', <span className="font-mono text-xs">{e.time}</span>],
    ['Client', <span className="font-mono">{e.client}</span>],
  ]
  if (e.kind === 'http') {
    rows.push(
      ['Site', <Link to={siteHref(e.host)}>{e.host}</Link>],
      ['Request', <span className="font-mono text-xs break-all">{`${e.method} ${e.uri}`}</span>],
      ['Protocol', `${e.proto ?? ''}${e.tls ? ' over TLS' : ''}`],
      ['Status', <StatusChip e={e} />],
      ['Size', bytes(e.size)],
      ['Duration', millis(e.duration_ms)],
      ['User agent', <span className="text-xs break-all">{e.user_agent || '—'}</span>],
      ['Referer', <span className="text-xs break-all">{e.referer || '—'}</span>],
    )
  } else {
    rows.push(
      ['Name', <span className="font-mono break-all">{e.host}</span>],
      ['Type', <span className="font-mono">{e.qtype}</span>],
      ['Result', <StatusChip e={e} />],
      ['Code', <span className="font-mono">{e.rcode}</span>],
      ['Answered by', e.server ?? (e.result === 'local' ? 'this agent' : '—')],
      ['Duration', millis(e.duration_ms)],
    )
  }
  if (e.error) rows.push(['Error', <span className="text-error break-words">{e.error}</span>])
  return (
    <Dialog
      wide
      title={e.kind === 'http' ? `${e.method ?? ''} ${e.host}` : `${e.qtype ?? ''} ${e.host}`}
      onClose={onClose}
      actions={<TextButton onClick={onClose}>Close</TextButton>}
    >
      <dl className="m-0 grid grid-cols-[8rem_1fr] gap-x-4 gap-y-2 text-on-surface">
        {rows.map(([k, v]) => (
          <div key={k} className="contents">
            <dt className="text-sm text-on-surface-variant">{k}</dt>
            <dd className="m-0 min-w-0">{v}</dd>
          </div>
        ))}
      </dl>
    </Dialog>
  )
}

/** The newest few, for the overview: follows the log, links to it. */
export function RecentRequests() {
  const { rows, error } = useLog(false)
  // As many rows as fit the height left (a row is 48 px, 2 px apart).
  const box = useRef<HTMLDivElement>(null)
  const [fits, setFits] = useState(8)
  useEffect(() => {
    const el = box.current
    if (!el) return
    const ro = new ResizeObserver(() => setFits(Math.max(0, Math.floor((el.clientHeight + 2) / 50))))
    ro.observe(el)
    return () => ro.disconnect()
  }, [rows === null])
  const recent = (rows ?? []).slice(0, fits)
  return (
    <section className={`flex min-h-0 flex-1 flex-col ${rows !== null && fits === 0 ? 'invisible' : ''}`}>
      <SectionTitle
        aside={
          <Link to="/logs" className="text-sm">
            All requests
          </Link>
        }
      >
        Latest requests
      </SectionTitle>
      {error && <Banner tone="error">{error}</Banner>}
      {rows === null && !error && <Spinner />}
      {rows !== null &&
        (recent.length === 0 ? (
          <Empty>Nothing yet: requests show here as they are answered.</Empty>
        ) : (
          <div ref={box} className="min-h-0 flex-1 overflow-hidden">
          <ul className="m-0 flex list-none flex-col gap-0.5 p-0">
            {recent.map((e) => (
              <li key={e.seq} className="flex min-h-12 items-center gap-3 rounded-[var(--radius-md3-xs)] bg-surface-container px-4 py-2 text-sm first:rounded-t-[var(--radius-md3-l)] last:rounded-b-[var(--radius-md3-l)]">
                <span className="w-20 shrink-0 text-xs text-on-surface-variant tabular-nums">{stamp(e.time)}</span>
                <Icon name={e.kind === 'dns' ? 'dns' : 'globe'} className="size-4 text-on-surface-variant" />
                <span className="min-w-0 flex-1 truncate">
                  {e.host}
                  <span className="ml-2 font-mono text-xs text-on-surface-variant">{e.kind === 'dns' ? e.qtype : `${e.method} ${e.uri}`}</span>
                </span>
                <StatusChip e={e} />
              </li>
            ))}
          </ul>
          </div>
        ))}
    </section>
  )
}
