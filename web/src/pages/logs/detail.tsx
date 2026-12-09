import { useEffect, useState, type ReactNode } from 'react'
import { ApiError, api, type LogEntry, type LogHeader, type LogRecord } from '../../api'
import { Banner, Card, CardTitle, Dialog, Fact, Facts, Spinner, TextButton, errText, fmtBytes, plural, useSnack } from '../../kit'
import { Icon } from '../../icons'
import { Link, siteHref } from '../../router'
import { logEntryHref, logsHref } from '../../route'
import { StatusChip, millis, size } from './table'

/*
 * One request or query, over the Requests page: what the list shows, and
 * what only the agent's copy of it holds (the headers, the upstream, the
 * DNS answer), read by its id. Its address is a link to it, for as long as
 * the agent keeps it.
 */

const GONE = "This request is no longer in the agent's memory: it keeps the last 5000, and forgets them when it restarts."

/**
 * The entry id names, over the page it was opened from (the agent's
 * Requests page, or with host a site's). row is the list's copy, shown at
 * once while the rest is read; with id '' (an agent older than this UI,
 * whose entries have none) only it is shown.
 */
export function EntryDialog({ id, row, host, onClose }: { id: string; row: LogEntry | null; host?: string; onClose: () => void }) {
  const [full, setFull] = useState<LogEntry | null>(null)
  const [gone, setGone] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (id === '') return
    let live = true
    setFull(null)
    setGone(false)
    setError('')
    api.logEntry(id).then(
      (e) => live && setFull(e),
      (err: unknown) => {
        if (!live) return
        if (err instanceof ApiError && err.status === 404) setGone(true)
        else setError(errText(err))
      },
    )
    return () => {
      live = false
    }
  }, [id])

  const e = full ?? row
  const back = (
    <Link to={logsHref(host)} className="text-sm">
      {host ? `${host}'s requests` : 'All requests'}
    </Link>
  )
  if (e === null) {
    return (
      <Dialog wide title={gone ? 'Request not found' : 'Request'} onClose={onClose} actions={<TextButton onClick={onClose}>Close</TextButton>}>
        {gone ? (
          <div className="flex flex-col items-start gap-3">
            <p className="m-0">{GONE}</p>
            {back}
          </div>
        ) : error ? (
          <Banner tone="error">{error}</Banner>
        ) : (
          <Spinner label="Reading the request" />
        )}
      </Dialog>
    )
  }

  // The detail, once read; until then a spinner where it goes.
  const pending = id !== '' && full === null && !gone && !error
  const missing = gone ? (
    <Banner tone="warn">{GONE}</Banner>
  ) : error ? (
    <Banner tone="error">{error}</Banner>
  ) : pending ? (
    <Spinner label="Reading the headers" />
  ) : null

  return (
    <Dialog
      wide
      title={e.kind === 'http' ? `${e.method ?? ''} ${e.host}` : `${e.qtype ?? ''} ${e.host}`}
      onClose={onClose}
      actions={
        <>
          {id !== '' && !gone && <CopyLink href={logEntryHref(id, host)} />}
          <TextButton onClick={onClose}>Close</TextButton>
        </>
      }
    >
      <div className="flex flex-col gap-3">
        {e.kind === 'http' ? <HTTP e={e} missing={missing} /> : <DNS e={e} loaded={full !== null} missing={missing} />}
      </div>
    </Dialog>
  )
}

function HTTP({ e, missing }: { e: LogEntry; missing: ReactNode }) {
  const d = e.detail
  return (
    <>
      <Card>
        <CardTitle>Request</CardTitle>
        <Facts labelWidth="8rem">
          <Fact label="Time">
            <span className="font-mono text-xs">{e.time}</span>
          </Fact>
          <Fact label="Request">
            <span className="font-mono text-xs break-all">{`${e.method ?? ''} ${e.uri ?? ''}`}</span>
          </Fact>
          <Fact label="Site">
            <Link to={siteHref(e.host)}>{e.host}</Link>
          </Fact>
          <Fact label="Client">
            <span className="font-mono">{e.client}</span>
          </Fact>
          <Fact label="Protocol">{e.proto || '—'}</Fact>
          <Fact label="TLS">{e.tls ? 'yes' : 'no'}</Fact>
          <Fact label="User agent">
            <span className="text-sm break-all">{e.user_agent || '—'}</span>
          </Fact>
          {e.referer && (
            <Fact label="Referer">
              <span className="text-sm break-all">{e.referer}</span>
            </Fact>
          )}
          {d && <Fact label="Body">{d.bytes_read ? fmtBytes(d.bytes_read) : 'none'}</Fact>}
          <Fact label="Headers">{d ? <Headers list={d.request_headers} omitted={d.request_headers_omitted} /> : missing}</Fact>
        </Facts>
      </Card>
      <Card>
        <CardTitle>Response</CardTitle>
        <Facts labelWidth="8rem">
          <Fact label="Status">
            <StatusChip e={e} />
          </Fact>
          <Fact label="Size">{size(e.size) || '0 B'}</Fact>
          <Fact label="Duration">{millis(e.duration_ms)}</Fact>
          {d && (
            <Fact label="Upstream">
              {d.upstream ? (
                <span>
                  <span className="font-mono">{d.upstream}</span>
                  <span className="text-on-surface-variant">
                    {d.upstream_status ? ` · answered ${d.upstream_status}` : ' · no answer'}
                    {d.upstream_ms ? ` in ${millis(d.upstream_ms)}` : ''}
                  </span>
                </span>
              ) : (
                <span className="text-on-surface-variant">none: the agent answered itself</span>
              )}
            </Fact>
          )}
          {e.error && (
            <Fact label="Error">
              <span className="break-words text-error">{e.error}</span>
            </Fact>
          )}
          <Fact label="Headers">{d ? <Headers list={d.response_headers} omitted={d.response_headers_omitted} /> : missing}</Fact>
        </Facts>
      </Card>
    </>
  )
}

/** Lookups a browser makes: their name is worth opening as a site. */
const BROWSED = new Set(['A', 'AAAA', 'HTTPS', 'CNAME'])

/** A link out of the app, in a new tab, with the open icon after it. */
function OutLink({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} target="_blank" rel="noreferrer" title={`Open ${href}`} className="inline-flex items-center gap-1 font-mono break-all">
      {children}
      <Icon name="open" className="size-4 shrink-0" />
    </a>
  )
}

function DNS({ e, loaded, missing }: { e: LogEntry; loaded: boolean; missing: ReactNode }) {
  const d = e.detail
  return (
    <>
      <Card>
        <CardTitle>Question</CardTitle>
        <Facts labelWidth="8rem">
          <Fact label="Time">
            <span className="font-mono text-xs">{e.time}</span>
          </Fact>
          <Fact label="Name">
            {e.host && BROWSED.has(e.qtype ?? '') ? (
              <OutLink href={`https://${e.host.replace(/\.$/, '')}/`}>{e.host}</OutLink>
            ) : (
              <span className="font-mono break-all">{e.host}</span>
            )}
          </Fact>
          <Fact label="Type">
            <span className="font-mono">{e.qtype}</span>
          </Fact>
          <Fact label="Client">
            <span className="font-mono">{e.client}</span>
          </Fact>
        </Facts>
      </Card>
      <Card>
        <CardTitle>Answer</CardTitle>
        <Facts labelWidth="8rem">
          <Fact label="Result">
            <StatusChip e={e} />
          </Fact>
          <Fact label="Code">
            <span className="font-mono">{e.rcode}</span>
          </Fact>
          <Fact label="Answered by">{e.server ?? (e.result === 'local' ? 'this agent' : '—')}</Fact>
          <Fact label="Duration">{millis(e.duration_ms)}</Fact>
          {e.error && (
            <Fact label="Error">
              <span className="break-words text-error">{e.error}</span>
            </Fact>
          )}
        </Facts>
        <div className="mt-2">
          {/* The agent's copy of an answer without records has no detail. */}
          {d ? (
            <Records list={d.answer ?? []} omitted={d.answer_omitted} truncated={d.truncated} />
          ) : loaded ? (
            <p className="m-0 text-sm">No records.</p>
          ) : (
            missing
          )}
        </div>
      </Card>
    </>
  )
}

/** Header lines, a value each, wrapped when long. */
function Headers({ list, omitted }: { list?: LogHeader[]; omitted?: number }) {
  if (!list?.length && !omitted) return <span className="text-on-surface-variant">none</span>
  return (
    <div>
      <dl className="m-0 grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] gap-x-3 gap-y-1 font-mono text-xs">
        {(list ?? []).map((h, i) => (
          <div key={i} className="contents">
            <dt className="text-on-surface-variant break-all">{h.name}</dt>
            <dd className="m-0 break-all whitespace-pre-wrap">
              {h.value === '•••' ? <span title="A credential: the agent never keeps its value">•••</span> : h.value}
            </dd>
          </div>
        ))}
      </dl>
      {!!omitted && <p className="m-0 mt-2 text-xs text-on-surface-variant">{plural(omitted, 'more value')} not kept: the agent keeps 2 KiB of headers each way.</p>}
    </div>
  )
}

/** A DNS answer's records. */
function Records({ list, omitted, truncated }: { list: LogRecord[]; omitted?: number; truncated?: boolean }) {
  return (
    <>
      {truncated && (
        <Banner tone="warn" className="mb-2">
          Too big for UDP: sent truncated, without records, for the client to ask again over TCP.
        </Banner>
      )}
      {list.length === 0 ? (
        !truncated && <p className="m-0 text-sm">No records.</p>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full border-collapse text-xs">
            <thead>
              <tr>
                {['Name', 'Type', 'TTL', 'Value'].map((h) => (
                  <th key={h} className="px-2 py-1.5 text-left text-[11px] font-semibold tracking-wider text-on-surface-variant uppercase first:pl-0">
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {list.map((r, i) => (
                <tr key={i} className="border-t border-outline-variant/50 align-top">
                  <td className="px-2 py-1.5 font-mono break-all first:pl-0">{r.name}</td>
                  <td className="px-2 py-1.5 font-mono">{r.type}</td>
                  <td className="px-2 py-1.5 tabular-nums">{r.ttl}</td>
                  <td className="px-2 py-1.5 font-mono break-all text-on-surface">{r.value}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {!!omitted && <p className="m-0 mt-2 text-xs text-on-surface-variant">{plural(omitted, 'more record')} not kept: the agent keeps 20.</p>}
    </>
  )
}

/**
 * Copies the entry's address. The clipboard API needs a secure context;
 * the UI is on plain HTTP until it has a name, so a hidden text area and
 * the older copy command stand in there.
 */
function CopyLink({ href }: { href: string }) {
  const snack = useSnack()
  const copy = async () => {
    const url = window.location.origin + href
    let ok = false
    try {
      if (window.isSecureContext && navigator.clipboard) {
        await navigator.clipboard.writeText(url)
        ok = true
      }
    } catch {
      // Refused (no permission): the fallback below.
    }
    if (!ok) {
      const focused = document.activeElement as HTMLElement | null
      const area = document.createElement('textarea')
      area.value = url
      area.readOnly = true
      area.className = 'fixed top-0 left-0 opacity-0'
      document.body.appendChild(area)
      area.select()
      try {
        ok = document.execCommand('copy')
      } catch {
        ok = false
      }
      area.remove()
      focused?.focus()
    }
    snack(ok ? 'Link copied' : `The link couldn't be copied: ${url}`, ok ? 'info' : 'error')
  }
  return (
    <TextButton icon="copy" onClick={() => void copy()}>
      Copy link
    </TextButton>
  )
}
