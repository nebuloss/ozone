import { useCallback, useEffect, useRef, useState } from 'react'
import { api, type LogEntry } from '../../api'
import { errText, useOnChange } from '../../kit'
import { READS } from '../../live'

/** How many entries a list starts with unless it asks otherwise: the server's default. */
export const LOG_TAIL = 500

/**
 * The log as rows, newest first, kept current by the live stream. With
 * host, only that site's requests (the server filters, so a quiet site's
 * aren't lost among the rest); tail is how many it starts with, keep how
 * many it holds at most, the oldest going first.
 */
export function useLog(paused: boolean, { host, tail = LOG_TAIL, keep = 2000 }: { host?: string; tail?: number; keep?: number } = {}) {
  const [rows, setRows] = useState<LogEntry[] | null>(null)
  const [error, setError] = useState('')
  const [waiting, setWaiting] = useState(0)
  const state = useRef({ boot: '', last: 0 })
  const [updatedAt, setUpdatedAt] = useState(0)
  const [refreshing, setRefreshing] = useState(false)

  const reset = useCallback(async () => {
    const p = await api.logs({ tail, host })
    state.current = { boot: p.boot, last: p.last }
    setRows([...p.entries].reverse())
    setWaiting(0)
    setError('')
    setUpdatedAt(Date.now())
  }, [tail, host])

  useEffect(() => {
    reset().catch((e: unknown) => setError(errText(e)))
  }, [reset])

  const poll = useCallback(async () => {
    if (rows === null) return
    setRefreshing(true)
    try {
      const p = await api.logs({ after: state.current.last, host })
      setUpdatedAt(Date.now())
      if (p.boot !== state.current.boot) {
        // The agent restarted: its log started over.
        await reset()
        return
      }
      // Moved on even when nothing came: filtered by host, the agent's
      // other entries needn't be looked at again.
      state.current.last = p.last
      if (p.entries.length === 0) return
      if (paused) {
        setWaiting((n) => n + p.entries.length)
        // Keep them: resuming shows them without another read.
      }
      setRows((old) => [...[...p.entries].reverse(), ...(old ?? [])].slice(0, keep))
      setError('')
    } catch {
      // Keep what is on screen; the next notice tries again.
    } finally {
      setRefreshing(false)
    }
  }, [rows, paused, reset, host, keep])

  useOnChange(READS.logs, poll)
  // The list holds keep rows at most: when more than that arrive while
  // paused, the newest push the older new ones out too, and resuming shows
  // keep of them, not all: the count stops there, with waitingMore.
  return { rows, error, waiting: Math.min(waiting, keep), waitingMore: waiting > keep, clearWaiting: () => setWaiting(0), updatedAt, refreshing }
}

/**
 * When the list was last read, after claudication's freshness line. It
 * changes every second, so it isn't a live region: a screen reader would
 * hear it all the time. Only the note (reconnecting) is announced.
 */
export function Freshness({ updatedAt, refreshing, note }: { updatedAt: number; refreshing: boolean; note: string }) {
  const [, tick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => tick((n) => n + 1), 1000)
    return () => window.clearInterval(t)
  }, [])
  const ago = Math.max(0, Math.round((Date.now() - updatedAt) / 1000))
  const when = updatedAt === 0 ? '' : refreshing ? 'updating…' : ago < 2 ? 'updated just now' : ago < 120 ? `updated ${ago} s ago` : `updated ${Math.round(ago / 60)} min ago`
  return (
    <span className="text-sm whitespace-nowrap text-on-surface-variant">
      {when}
      {when && note && ' · '}
      <span aria-live="polite">{note}</span>
    </span>
  )
}
