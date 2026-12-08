import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { api, type Notice } from './api'
import { Icon, type IconName } from './icons'
import { Avatar, FilterChips, IconButton, TextButton, fmtAgo, useAction, useLoad, type MarkTone } from './kit'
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

const SEVERITY: Record<Severity, { icon: IconName; tone: MarkTone; label: string }> = {
  error: { icon: 'fail', tone: 'bad', label: 'To fix' },
  warn: { icon: 'warn', tone: 'warn', label: 'Warnings' },
  info: { icon: 'info', tone: 'plain', label: 'Info' },
}

const GROUPS: { kind: Notice['kind']; label: string; icon: IconName }[] = [
  { kind: 'agent', label: 'Agent', icon: 'dashboard' },
  { kind: 'site', label: 'Sites', icon: 'globe' },
  { kind: 'server', label: 'DNS servers', icon: 'dns' },
  { kind: 'certificate', label: 'Certificates', icon: 'cert' },
]

function NoticeRow({ n, onOpen, onMark }: { n: Notice; onOpen: () => void; onMark: (ids: string[]) => Promise<void> }) {
  const s = SEVERITY[n.severity]
  const [busy, setBusy] = useState(false)
  const at = fmtAgo(n.since)
  const body = (
    <>
      <Avatar size="sm" icon={s.icon} tone={s.tone} />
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
      <span className="mt-2 mr-1.5">
        <IconButton
          icon="read"
          label="Mark as read"
          disabled={busy}
          onClick={() => {
            setBusy(true)
            void onMark([n.id]).finally(() => setBusy(false))
          }}
        />
      </span>
    </li>
  )
}

function NoticeCenter({ notices, onClose }: { notices: Notice[]; onClose: () => void }) {
  const [only, setOnly] = useState<Severity | 'all'>('all')
  const marking = useAction()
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
    await marking.run(() => api.markNotices(ids))
  }
  const filters: { id: Severity | 'all'; label: string; icon?: IconName; count: number }[] = [
    { id: 'all', label: 'All', count: notices.length },
    ...(['error', 'warn', 'info'] as const).map((s) => ({
      id: s,
      label: SEVERITY[s].label,
      icon: SEVERITY[s].icon,
      count: notices.filter((n) => n.severity === s).length,
    })),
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
          <IconButton icon="close" label="Close" onClick={onClose} />
        </div>
        {notices.length === 0 ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-3 py-16 text-center">
            <Avatar size="lg" icon="done" tone="ok" />
            <span className="text-base text-on-surface">Nothing needs you</span>
            <span className="text-xs text-on-surface-variant">No site, DNS server or certificate has a problem now. This updates as things change.</span>
          </div>
        ) : (
          <div className="flex flex-col gap-5">
            <div className="flex flex-wrap items-center gap-2">
              <FilterChips
                label="Show"
                className="flex-1"
                options={filters.filter((f) => f.id === 'all' || f.count > 0)}
                value={only}
                onChange={setOnly}
              />
              {shown.length > 0 && (
                <TextButton
                  icon="read"
                  disabled={marking.busy}
                  onClick={() => void mark(shown.map((n) => n.id))}
                >
                  Mark all as read
                </TextButton>
              )}
            </div>
            {marking.error && <p className="m-0 text-sm text-error">{marking.error}</p>}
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
  const { data } = useLoad('notices', () => api.notices(), [], READS.notices)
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
