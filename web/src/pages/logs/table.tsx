import { useEffect, useRef, useState, type ReactNode } from 'react'
import { type LogEntry } from '../../api'
import { Icon } from '../../icons'
import { Banner, Chip, Empty, SectionTitle, Spinner, fmtBytes } from '../../kit'
import { Link } from '../../router'
import { useLog } from './use-log'

/* The log's rows, as a table row and as the overview's short list (detail.tsx opens one). */

export type Narrow = { field: 'client' | 'host' | 'status'; value: string }

type Tone = 'ok' | 'warn' | 'bad' | 'plain'

export function toneOf(e: LogEntry): Tone {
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

export const statusOf = (e: LogEntry) => (e.kind === 'dns' ? (e.result ?? e.rcode ?? '') : String(e.status ?? 'failed'))

export function stamp(iso: string) {
  const d = new Date(iso)
  const today = new Date().toDateString() === d.toDateString()
  const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
  return today ? time : `${d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })} ${time}`
}

export function millis(ms: number) {
  if (ms < 1) return '<1ms'
  return ms < 1000 ? `${Math.round(ms)}ms` : `${(ms / 1000).toFixed(1)}s`
}

/** A response's size; '' when it has none. */
export const size = (n: number | undefined) => (n === undefined ? '' : fmtBytes(n))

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

export function StatusChip({ e }: { e: LogEntry }) {
  const tone = toneOf(e)
  return <Chip tone={tone === 'plain' ? 'plain' : tone}>{statusOf(e)}</Chip>
}

export function Row({ e, host, onOpen, onNarrow }: { e: LogEntry; host?: string; onOpen: () => void; onNarrow: (n: Narrow) => void }) {
  return (
    <tr onClick={onOpen} className="state-layer cursor-pointer border-b border-outline-variant/50 last:border-0 hover:bg-surface-low">
      <Cell className="whitespace-nowrap text-on-surface-variant tabular-nums">
        {/* The row opens on a click; this is the way in from the keyboard. */}
        <button
          type="button"
          title={e.time}
          aria-label={`${stamp(e.time)}: show the details`}
          onClick={(ev) => {
            ev.stopPropagation()
            onOpen()
          }}
          className="state-layer cursor-pointer rounded-[var(--radius-md3-s)] border-0 bg-transparent p-0 text-left text-inherit hover:underline"
        >
          {stamp(e.time)}
        </button>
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
      <Cell className="whitespace-nowrap text-on-surface-variant tabular-nums">{e.kind === 'http' ? size(e.size) : ''}</Cell>
    </tr>
  )
}

/** The newest few, for the overview: follows the log, links to it. */
export function RecentRequests() {
  // The overview shows a handful: it asks for few, not the log page's 500.
  const { rows, error } = useLog(false, { tail: 20, keep: 20 })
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
