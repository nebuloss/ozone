import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { api, type Notice } from './api'
import { Icon, type IconName } from './icons'
import { TextButton, useLoad } from './kit'
import { READS } from './live'
import { follow } from './router'

/*
 * The notification centre, after claudication's: what needs the operator
 * now (a site whose upstream is down, a DNS server that doesn't answer, a
 * certificate about to expire), worked out by the UI from the agent's state
 * on every read. A notice goes once its problem does, and each is a link to
 * where it is dealt with. One marked read goes too, until its problem is
 * gone and comes back.
 *
 * Read through the bell in the header: its count in the colour of the
 * worst, and the centre, a sheet along the window's edge, on a click.
 */

type Severity = Notice['severity']

const SEVERITY: Record<Severity, { icon: IconName; tone: string; label: string }> = {
  error: { icon: 'fail', tone: 'bg-error-container text-on-error-container', label: 'To fix' },
  warn: { icon: 'warn', tone: 'bg-warning-container text-on-warning-container', label: 'Warnings' },
  info: { icon: 'info', tone: 'bg-surface-highest text-on-surface-variant', label: 'Info' },
}

const GROUPS: { kind: Notice['kind']; label: string; icon: IconName }[] = [
  { kind: 'agent', label: 'Agent', icon: 'dashboard' },
  { kind: 'site', label: 'Sites', icon: 'globe' },
  { kind: 'server', label: 'DNS servers', icon: 'dns' },
  { kind: 'certificate', label: 'Certificates', icon: 'cert' },
]

function ago(iso: string | undefined): string {
  if (!iso) return ''
  const seconds = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000)
  if (seconds < 60) return 'just now'
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`
  if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`
  return `${Math.floor(seconds / 86400)}d ago`
}

function NoticeRow({ n, onOpen, onMark }: { n: Notice; onOpen: () => void; onMark: (ids: string[]) => Promise<void> }) {
  const s = SEVERITY[n.severity]
  const [busy, setBusy] = useState(false)
  const at = ago(n.since)
  const body = (
    <>
      <span className={`grid size-9 shrink-0 place-items-center rounded-full ${s.tone}`}>
        <Icon name={s.icon} className="size-5" />
      </span>
      <span className="flex min-w-0 flex-1 flex-col gap-1">
        <span className="text-sm font-medium break-words text-on-surface">{n.title}</span>
        {n.detail && <span className="line-clamp-3 text-xs break-words text-on-surface-variant">{n.detail}</span>}
        {at && <span className="text-xs text-on-surface-variant tabular-nums">{at}</span>}
      </span>
      {n.link && <Icon name="chevron" className="mt-2 size-5 text-on-surface-variant" />}
    </>
  )
  const row = 'flex min-w-0 flex-1 gap-3 p-3 text-on-surface no-underline'
  return (
    <li className="flex items-start rounded-[var(--radius-md3-l)] bg-surface-lowest">
      {n.link ? (
        <a
          href={n.link}
          onClick={(e) => {
            follow(n.link!)(e)
            onOpen()
          }}
          className={`${row} state-layer rounded-[var(--radius-md3-l)]`}
        >
          {body}
        </a>
      ) : (
        <div className={row}>{body}</div>
      )}
      <button
        type="button"
        aria-label="Mark as read"
        title="Mark as read"
        disabled={busy}
        onClick={() => {
          setBusy(true)
          void onMark([n.id]).finally(() => setBusy(false))
        }}
        className="state-layer mt-2.5 mr-2 grid size-9 shrink-0 cursor-pointer place-items-center rounded-full border-0 bg-transparent text-on-surface-variant disabled:opacity-50"
      >
        <Icon name="read" className="size-5" />
      </button>
    </li>
  )
}

function NoticeCenter({ notices, onClose }: { notices: Notice[]; onClose: () => void }) {
  const [only, setOnly] = useState<Severity | 'all'>('all')
  const [error, setError] = useState('')
  const [marking, setMarking] = useState(false)
  const panel = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  close.current = onClose
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    panel.current?.focus()
    const key = (e: KeyboardEvent) => e.key === 'Escape' && close.current()
    document.addEventListener('keydown', key)
    return () => {
      document.removeEventListener('keydown', key)
      prev?.focus()
    }
  }, [])
  const shown = only === 'all' ? notices : notices.filter((n) => n.severity === only)
  // The list follows from the live stream: the mark tells every tab.
  const mark = async (ids: string[]) => {
    setError('')
    try {
      await api.markNotices(ids)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }
  const filters: { id: Severity | 'all'; label: string; n: number }[] = [
    { id: 'all', label: 'All', n: notices.length },
    ...(['error', 'warn', 'info'] as const).map((s) => ({ id: s, label: SEVERITY[s].label, n: notices.filter((n) => n.severity === s).length })),
  ]
  return createPortal(
    <div className="fixed inset-0 z-50 flex justify-end">
      <div className="fixed inset-0 bg-black/30 [animation:fade_150ms]" onClick={onClose} />
      <div
        ref={panel}
        role="dialog"
        aria-modal="true"
        aria-label="Notifications"
        tabIndex={-1}
        className="relative flex h-full w-full max-w-md flex-col overflow-y-auto overscroll-contain rounded-l-[var(--radius-md3-xl)] bg-surface-high p-6 shadow-xl outline-none [animation:sheet-in_180ms_cubic-bezier(.2,0,0,1)]"
      >
        <div className="mb-4 flex items-start justify-between gap-4">
          <h2 className="m-0 text-xl leading-7 font-normal text-on-surface">Notifications</h2>
          <button
            type="button"
            aria-label="Close"
            onClick={onClose}
            className="state-layer grid size-10 cursor-pointer place-items-center rounded-full border-0 bg-transparent text-on-surface-variant"
          >
            <Icon name="close" className="size-6" />
          </button>
        </div>
        {notices.length === 0 ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-3 py-16 text-center">
            <span className="grid size-14 place-items-center rounded-full bg-success-container text-on-success-container">
              <Icon name="done" className="size-7" />
            </span>
            <span className="text-base text-on-surface">Nothing needs you</span>
            <span className="text-xs text-on-surface-variant">No site, DNS server or certificate has a problem now. This updates as things change.</span>
          </div>
        ) : (
          <div className="flex flex-col gap-5">
            <div className="flex flex-wrap items-center gap-2">
              <div className="flex flex-1 flex-wrap gap-2" role="radiogroup" aria-label="Show">
                {filters
                  .filter((f) => f.id === 'all' || f.n > 0)
                  .map((f) => (
                    <button
                      key={f.id}
                      type="button"
                      role="radio"
                      aria-checked={f.id === only}
                      onClick={() => setOnly(f.id)}
                      className={`state-layer flex h-8 cursor-pointer items-center gap-1.5 rounded-[var(--radius-md3-s)] border px-3 text-xs font-medium ${
                        f.id === only ? 'border-transparent bg-secondary-container text-on-secondary-container' : 'border-outline-variant bg-transparent text-on-surface-variant'
                      }`}
                    >
                      {f.id !== 'all' && <Icon name={SEVERITY[f.id].icon} className="size-4" />}
                      {f.label}
                      <span className="tabular-nums opacity-70">{f.n}</span>
                    </button>
                  ))}
              </div>
              {shown.length > 0 && (
                <TextButton
                  icon="read"
                  disabled={marking}
                  onClick={() => {
                    setMarking(true)
                    void mark(shown.map((n) => n.id)).finally(() => setMarking(false))
                  }}
                >
                  Mark all as read
                </TextButton>
              )}
            </div>
            {error && <p className="m-0 text-sm text-error">{error}</p>}
            {GROUPS.map((g) => {
              const items = shown.filter((n) => n.kind === g.kind)
              if (items.length === 0) return null
              return (
                <section key={g.kind} aria-label={g.label}>
                  <h3 className="m-0 mb-2 flex items-center gap-2 text-xs font-semibold tracking-wide text-on-surface-variant uppercase">
                    <Icon name={g.icon} className="size-4" />
                    {g.label}
                    <span className="tabular-nums">{items.length}</span>
                  </h3>
                  <ul className="m-0 flex list-none flex-col gap-2 p-0">
                    {items.map((n) => (
                      <NoticeRow key={n.id} n={n} onOpen={onClose} onMark={mark} />
                    ))}
                  </ul>
                </section>
              )
            })}
          </div>
        )}
      </div>
    </div>,
    document.body,
  )
}

/** The header's bell: how many notices, in the colour of the worst, and the centre on a click. */
export function NoticeBell() {
  const { data } = useLoad(() => api.notices(), [], READS.notices)
  const [open, setOpen] = useState(false)
  const notices = (data ?? []).filter((n) => !n.read)
  const worst = notices.some((n) => n.severity === 'error')
    ? 'bg-error text-on-error'
    : notices.some((n) => n.severity === 'warn')
      ? 'bg-warning text-surface-lowest'
      : 'bg-surface-highest text-on-surface'
  const label = notices.length === 0 ? 'Notifications: nothing needs you' : `Notifications: ${notices.length}`
  return (
    <>
      <button
        type="button"
        aria-label={label}
        title={label}
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen(true)}
        className="state-layer relative grid size-10 shrink-0 cursor-pointer place-items-center rounded-full border border-outline bg-transparent text-on-surface-variant"
      >
        <Icon name="bell" className="size-5" />
        {notices.length > 0 && (
          <span className={`absolute -top-1 -right-1 grid h-5 min-w-5 place-items-center rounded-full px-1 text-[0.6875rem] font-medium tabular-nums ${worst}`}>
            {notices.length}
          </span>
        )}
      </button>
      {open && <NoticeCenter notices={notices} onClose={() => setOpen(false)} />}
    </>
  )
}
