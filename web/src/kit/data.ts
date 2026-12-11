import { useCallback, useEffect, useRef, useState } from 'react'
import { liveStream, type Topic } from '../live'

/* Loading data, and saying it: errors, counts, sizes, times. */

/**
 * Run tick whenever one of the topics changes (live.ts), one run at a time:
 * a notice during a run makes one more run after it. While the stream is
 * down, every 30 seconds instead, as long as the tab is visible.
 */
export function useOnChange(on: readonly Topic[] | undefined, tick: () => Promise<unknown> | void) {
  const ref = useRef(tick)
  ref.current = tick
  const key = on?.join(',') ?? ''
  useEffect(() => {
    if (key === '') return
    let running = false
    let again = false
    const fire = async () => {
      if (running) {
        again = true
        return
      }
      running = true
      try {
        do {
          again = false
          await ref.current()
        } while (again)
      } finally {
        running = false
      }
    }
    const off = liveStream.on(key.split(',') as Topic[], () => void fire())
    const floor = window.setInterval(() => {
      if (!liveStream.live && document.visibilityState === 'visible') void fire()
    }, 30_000)
    return () => {
      off()
      window.clearInterval(floor)
    }
  }, [key])
}

/**
 * What each read last returned, by the read's key and its arguments (deps):
 * a screen opened again shows it at once, and reads afresh behind it,
 * rather than a spinner for every move between sections.
 */
const lastRead = new Map<string, unknown>()

/** Forget every read: on signing out, nothing of the session is kept. */
export function forgetReads() {
  lastRead.clear()
}

/**
 * Load data, again when deps change, and in the background whenever a topic
 * it reads changes. A background read keeps what is on screen: it never
 * shows a spinner, and a failure leaves the last good data.
 *
 * name is the read's key in the cache of last reads, with deps: screens
 * reading the same thing share a name, and two reads returning different
 * data must not.
 */
export function useLoad<T>(name: string, load: () => Promise<T>, deps: unknown[] = [], on?: readonly Topic[]) {
  const key = name + JSON.stringify(deps)
  const [data, setData] = useState<T | null>(() => (lastRead.get(key) as T | undefined) ?? null)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(() => !lastRead.has(key))
  // Showing the last read while the fresh one is on its way: a form seeds
  // itself from the fresh one only.
  const [stale, setStale] = useState(() => lastRead.has(key))
  const [tick, setTick] = useState(0)
  const loadRef = useRef(load)
  loadRef.current = load
  const keyRef = useRef(key)
  keyRef.current = key
  const gen = useRef(0)
  useEffect(() => {
    const mine = ++gen.current
    const k = keyRef.current
    const cached = lastRead.get(k) as T | undefined
    if (cached !== undefined) setData(cached)
    setLoading(cached === undefined)
    setStale(cached !== undefined)
    loadRef
      .current()
      .then((d) => {
        lastRead.set(k, d)
        if (gen.current === mine) {
          setData(d)
          setError('')
          setStale(false)
        }
      })
      .catch((e: unknown) => gen.current === mine && setError(errText(e)))
      .finally(() => {
        if (gen.current !== mine) return
        setLoading(false)
        setStale(false)
      })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, tick])
  useEffect(
    () => () => {
      gen.current++
    },
    [],
  )
  useOnChange(on, async () => {
    const mine = gen.current
    try {
      const d = await loadRef.current()
      lastRead.set(keyRef.current, d)
      if (gen.current === mine) {
        setData(d)
        setError('')
      }
    } catch {
      // Keep what is on screen; a 401 has already signed the app out.
    }
  })
  const reload = useCallback(() => setTick((t) => t + 1), [])
  return { data, error, loading, stale, reload }
}

/** Whether the live stream is up. */
export function useLive() {
  const [live, setLive] = useState(liveStream.live)
  useEffect(() => liveStream.watch(setLive), [])
  return live
}

/** What went wrong, as a line to show: an Error's message (the API's own), else the value itself. */
export const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

/** A count and what it counts: 1 site, 2 sites; many is the plural when it isn't word + s. */
export const plural = (n: number, word: string, many = `${word}s`) => `${n} ${n === 1 ? word : many}`

export function fmtDay(iso: string | null | undefined) {
  return iso ? iso.slice(0, 10) : ''
}

/**
 * A size in bytes, in powers of 1024, with one decimal: B, kB, MB, GB, or
 * with iec the KiB, MiB, GiB of process memory.
 */
export function fmtBytes(n: number, iec = false) {
  const units = iec ? ['KiB', 'MiB', 'GiB'] : ['kB', 'MB', 'GB']
  if (n < 1024) return `${n} B`
  let i = 0
  let v = n / 1024
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(1)} ${units[i]}`
}

const secondsSince = (iso: string) => Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000)

/** How long ago, roughly, for a list: just now, 5m ago, 3h ago, 2d ago; '' for never. */
export function fmtAgo(iso: string | undefined): string {
  if (!iso) return ''
  const s = secondsSince(iso)
  if (s < 60) return 'just now'
  if (s < 3600) return `${Math.floor(s / 60)}m ago`
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`
  return `${Math.floor(s / 86400)}d ago`
}

/** How long since, to two units, for an uptime: 42s, 5m, 3h 12m, 2d 4h; never without a time. */
export function fmtSince(iso: string | undefined): string {
  if (!iso) return 'never'
  const s = secondsSince(iso)
  if (s < 60) return `${Math.floor(s)}s`
  if (s < 3600) return `${Math.floor(s / 60)}m`
  if (s < 86400) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
  return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`
}

/**
 * Puts text on the clipboard; resolves to whether it did. The clipboard API
 * needs a secure context; the UI is on plain HTTP until it has a name, so a
 * hidden text area and the older copy command stand in there.
 */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (window.isSecureContext && navigator.clipboard) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // Refused (no permission): the fallback below.
  }
  const focused = document.activeElement as HTMLElement | null
  const area = document.createElement('textarea')
  area.value = text
  area.readOnly = true
  area.className = 'fixed top-0 left-0 opacity-0'
  document.body.appendChild(area)
  area.select()
  let ok = false
  try {
    ok = document.execCommand('copy')
  } catch {
    ok = false
  }
  area.remove()
  focused?.focus()
  return ok
}
