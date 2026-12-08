import { useCallback, useEffect, useRef, useState } from 'react'
import { api, type LogEntry } from '../../api'
import { errText, useOnChange } from '../../kit'
import { READS } from '../../live'

/** Rows kept on screen; the oldest go first. */
const KEEP = 2000

/** The log as rows, newest first, kept current by the live stream. */
export function useLog(paused: boolean) {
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
    reset().catch((e: unknown) => setError(errText(e)))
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
export function Freshness({ updatedAt, refreshing, note }: { updatedAt: number; refreshing: boolean; note: string }) {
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
