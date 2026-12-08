/*
 * The live side of the app, after claudication's api/live.ts: one
 * EventSource per tab, on the union of the topics the mounted screens read,
 * carrying only "this changed" notices. A screen then reads its data again
 * through the ordinary API.
 *
 * When the stream drops, every screen reads again once it is back, since
 * notices were missed. When the browser gives up on it (a 401 after the UI
 * restarted, which forgets sessions), every screen reads at once: the 401
 * that comes back is what puts the login screen up, in place.
 */

/** The topics, in the order internal/live lists them. */
export const TOPICS = ['sites', 'certificates', 'checks', 'config', 'logs', 'notices'] as const
export type Topic = (typeof TOPICS)[number]

/** Which topics each read depends on. */
export const READS = {
  overview: ['checks', 'sites', 'certificates', 'config'],
  checks: ['checks'],
  sites: ['sites', 'certificates', 'config'],
  certificates: ['certificates', 'sites', 'config'],
  dns: ['config', 'sites'],
  config: ['config', 'sites', 'certificates'],
  logs: ['logs'],
  notices: ['notices', 'checks', 'certificates', 'config', 'sites'],
} as const satisfies Record<string, readonly Topic[]>

type Listener = { topics: readonly Topic[]; fn: () => void }

const SETTLE_MS = 50
const GATHER_MS = 30
const RETRY_MS = 5000

/**
 * The least time between two reads for a topic, as claudication's request
 * list polls every 10 s: the access log changes with every request, and a
 * read per entry is a request per request. Notices that come sooner are
 * gathered into one read when the time is up. Other topics change when
 * someone edits something, and are read at once.
 */
const PACE_MS: Partial<Record<Topic, number>> = { logs: 10_000 }

const LIVE_KEY = 'ozone.live'
const LIVE_EVENT = 'ozone:live'

/** The Live switch, on unless turned off; one setting for every tab. */
function readEnabled() {
  try {
    return window.localStorage.getItem(LIVE_KEY) !== 'off'
  } catch {
    return true
  }
}

class LiveStream {
  private listeners = new Set<Listener>()
  private source: EventSource | null = null
  private opened = ''
  private timer = 0
  private retry = 0
  private dropped = false
  private due = new Set<Listener>()
  private gather = 0
  private watchers = new Set<(live: boolean) => void>()
  private connected = false
  private on_ = readEnabled()
  private last = new Map<Topic, number>()
  private paced = new Map<Topic, number>()

  constructor(private url: string) {
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible' && this.on_) this.fireAll()
      this.schedule()
    })
    const sync = () => {
      const v = readEnabled()
      if (v === this.on_) return
      this.on_ = v
      // Back on: what changed meanwhile is read once.
      if (v) this.fireAll()
      for (const w of this.watchers) w(this.connected)
      this.schedule()
    }
    window.addEventListener(LIVE_EVENT, sync)
    window.addEventListener('storage', sync)
  }

  /** The Live switch: off, nothing reads by itself. */
  get enabled() {
    return this.on_
  }

  setEnabled(on: boolean) {
    try {
      window.localStorage.setItem(LIVE_KEY, on ? 'on' : 'off')
    } catch {
      // Not remembered, but this tab still follows it.
    }
    window.dispatchEvent(new Event(LIVE_EVENT))
  }

  /** Call fn when any of topics changes; returns the way to stop. */
  on(topics: readonly Topic[], fn: () => void): () => void {
    const l = { topics, fn }
    this.listeners.add(l)
    this.schedule()
    return () => {
      this.listeners.delete(l)
      this.due.delete(l)
      this.schedule()
    }
  }

  /** Whether the stream is up: screens poll slowly while it is not. */
  get live() {
    return this.connected
  }

  watch(fn: (live: boolean) => void): () => void {
    this.watchers.add(fn)
    return () => this.watchers.delete(fn)
  }

  /** Close and forget: on sign-out, so a lapsed session isn't retried. */
  reset() {
    this.close()
    this.opened = ''
  }

  private setConnected(v: boolean) {
    if (v === this.connected) return
    this.connected = v
    for (const w of this.watchers) w(v)
  }

  private schedule() {
    window.clearTimeout(this.timer)
    this.timer = window.setTimeout(() => this.open(), SETTLE_MS)
  }

  /**
   * The topics to stream: those the mounted screens read, and those already
   * streamed but the log. A move between sections then rarely opens the
   * stream again: reopening costs a round trip, and on plain HTTP/1.1 a
   * connection, under every read of the screen being opened. Only the log,
   * which keeps the UI reading the agent's, is dropped once unwatched.
   */
  private wanted(): string {
    if (document.visibilityState === 'hidden' || !this.on_) return ''
    const set = new Set<Topic>()
    for (const t of this.opened.split(',')) if (t !== '' && t !== 'logs') set.add(t as Topic)
    for (const l of this.listeners) for (const t of l.topics) set.add(t)
    return TOPICS.filter((t) => set.has(t)).join(',')
  }

  private close() {
    this.source?.close()
    this.source = null
    window.clearTimeout(this.retry)
    this.setConnected(false)
  }

  private open(force = false) {
    const topics = this.wanted()
    if (!force && topics === this.opened && (this.source !== null || topics === '')) return
    this.close()
    this.opened = topics
    if (topics === '') return
    const es = new EventSource(`${this.url}?topics=${topics}`, { withCredentials: true })
    this.source = es
    for (const t of topics.split(',')) es.addEventListener(t, () => this.fire(t as Topic))
    es.addEventListener('resync', () => this.fireAll())
    es.onopen = () => {
      this.setConnected(true)
      if (this.dropped) {
        this.dropped = false
        this.fireAll()
      }
    }
    es.onerror = () => {
      this.dropped = true
      this.setConnected(false)
      if (es.readyState === EventSource.CLOSED) {
        // The browser won't retry (a 401, a 502): read now, so a lapsed
        // session shows the login screen, and try again later.
        this.fireAll()
        this.retry = window.setTimeout(() => this.open(true), RETRY_MS)
      }
    }
  }

  private fire(t: Topic) {
    const pace = PACE_MS[t]
    if (pace !== undefined) {
      const wait = (this.last.get(t) ?? 0) + pace - Date.now()
      if (wait > 0) {
        // Once, when the time is up, for every notice until then.
        if (!this.paced.has(t))
          this.paced.set(
            t,
            window.setTimeout(() => {
              this.paced.delete(t)
              if (this.on_ && document.visibilityState === 'visible') this.fire(t)
            }, wait),
          )
        return
      }
      this.last.set(t, Date.now())
    }
    for (const l of this.listeners) if (l.topics.includes(t)) this.due.add(l)
    this.tell()
  }

  private fireAll() {
    for (const l of this.listeners) this.due.add(l)
    this.tell()
  }

  private tell() {
    if (this.gather !== 0) return
    this.gather = window.setTimeout(() => {
      this.gather = 0
      const due = [...this.due]
      this.due.clear()
      for (const l of due) l.fn()
    }, GATHER_MS)
  }
}

export const liveStream = new LiveStream('/api/events')
