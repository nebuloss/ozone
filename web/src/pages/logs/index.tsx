import { useEffect, useMemo, useRef, useState } from 'react'
import { type LogEntry } from '../../api'
import { Banner, Chip, Empty, PageHeader, SearchField, Segmented, Spinner, TextButton, TonalButton, useLive } from '../../kit'
import { logEntryHref, logsHref, navigate } from '../../route'
import { EntryDialog } from './detail'
import { Row, statusOf, toneOf, type Narrow } from './table'
import { Freshness, LOG_TAIL, useLog } from './use-log'

/*
 * The agent's requests and DNS queries, as they happen: claudication's
 * request log, fed by the same notices. The agent keeps the last 5000 in
 * memory; this shows the newest, follows new ones while it is not paused,
 * and narrows by clicking a value in a row. A row opens over the page at
 * its own address (/logs/r/<id>, entry), which is a link to it.
 */

type Kind = 'all' | 'http' | 'dns'
type Outcome = 'all' | 'errors'

export function Logs({ host, entry }: { host?: string; entry?: string }) {
  const [paused, setPaused] = useState(false)
  // A site's page asks for its own requests: the newest 500 of all hosts
  // may hold none of a quiet site's.
  const { rows, error, waiting, waitingMore, clearWaiting, updatedAt, refreshing } = useLog(paused, { host })
  // While paused, the rows on screen stay as they were: new ones are held.
  const [frozen, setFrozen] = useState<LogEntry[] | null>(null)
  const [kind, setKind] = useState<Kind>(host ? 'http' : 'all')
  const [outcome, setOutcome] = useState<Outcome>('all')
  const [narrow, setNarrow] = useState<Narrow[]>([])
  const [q, setQ] = useState('')
  // The row last opened from the list, shown at once while its detail is
  // read. local: a row of an agent older than this UI, which has no id,
  // so no address of its own.
  const [picked, setPicked] = useState<LogEntry | null>(null)
  const [local, setLocal] = useState<LogEntry | null>(null)
  // Opened from the list, closing goes back to it, as Back would; opened
  // from a link, closing goes to the list (there is no "back" in the app).
  const openedHere = useRef(false)
  useEffect(() => {
    if (!entry) openedHere.current = false
  }, [entry])
  const live = useLive()

  const openRow = (e: LogEntry) => {
    if (!e.id) {
      setLocal(e)
      return
    }
    setPicked(e)
    openedHere.current = true
    navigate(logEntryHref(e.id, host))
  }
  const close = () => {
    if (openedHere.current) {
      openedHere.current = false
      window.history.back()
    } else navigate(logsHref(host))
  }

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
        (kind === 'all' || e.kind === kind) &&
        (outcome === 'all' || toneOf(e) === 'bad' || toneOf(e) === 'warn') &&
        narrow.every((n) => (n.field === 'status' ? statusOf(e) === n.value : e[n.field] === n.value)) &&
        (needle === '' ||
          e.host.includes(needle) ||
          e.client.includes(needle) ||
          (e.uri ?? '').toLowerCase().includes(needle) ||
          (e.user_agent ?? '').toLowerCase().includes(needle)),
    )
  }, [rows, frozen, paused, kind, outcome, narrow, q])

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
            ? `What clients asked ${host}, newest first, as it happens: the newest ${LOG_TAIL} to begin with, out of the last 5000 requests and queries the agent keeps in memory.`
            : `Every HTTP request the agent proxies and every DNS query it answers, newest first, as it happens: the newest ${LOG_TAIL} to begin with, out of the last 5000 the agent keeps in memory.`
        }
        actions={
          <>
            <Freshness updatedAt={updatedAt} refreshing={refreshing} note={paused ? 'paused' : live ? '' : 'reconnecting'} />
            <TonalButton icon={paused ? 'play' : 'pause'} onClick={() => pause(!paused)}>
              {paused ? (waiting > 0 ? `Resume (${waiting}${waitingMore ? '+' : ''} new)` : 'Resume') : 'Pause'}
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
            <Chip key={n.field} title="Remove this filter" onRemove={() => setNarrow((l) => l.filter((x) => x !== n))}>
              {n.field}: <span className="max-w-[26ch] truncate font-mono">{n.value}</span>
            </Chip>
          ))}
          <TextButton onClick={() => setNarrow([])}>Clear</TextButton>
        </div>
      )}

      {error && <Banner tone="error" className="mb-4">{error}</Banner>}
      {rows === null && !error && <Spinner label="Reading the log" />}
      {rows !== null &&
        (shown.length === 0 ? (
          <Empty>
            {(rows ?? []).length > 0
              ? 'Nothing matches. New requests that do appear as they arrive.'
              : host
                ? `Nothing logged for ${host} yet. Its requests appear here the moment they are answered.`
                : 'Nothing logged since the agent started. Requests appear here the moment they are answered.'}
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
                    <Row key={e.seq} e={e} host={host} onOpen={() => openRow(e)} onNarrow={add} />
                  ))}
                </tbody>
              </table>
            </div>
            <p className="mt-3 mb-0 text-xs text-on-surface-variant">
              {shown.length} shown · {lastMinute} in the last minute
            </p>
          </>
        ))}
      {entry && (
        <EntryDialog
          key={entry}
          id={entry}
          row={picked?.id === entry ? picked : ((rows ?? []).find((r) => r.id === entry) ?? null)}
          host={host}
          onClose={close}
        />
      )}
      {local && <EntryDialog id="" row={local} host={host} onClose={() => setLocal(null)} />}
    </>
  )
}
