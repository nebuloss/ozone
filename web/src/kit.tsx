import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react'
import { createPortal } from 'react-dom'
import { Icon, type IconName } from './icons'
import { Link } from './router'
import { liveStream, type Topic } from './live'

/* Material 3 primitives shared by every page. */

export function Card({ children, className = '' }: { children: ReactNode; className?: string }) {
  return <section className={`rounded-[var(--radius-md3-l)] bg-surface-low p-5 ${className}`}>{children}</section>
}

export function CardTitle({
  children,
  aside,
  icon,
  description,
}: {
  children: ReactNode
  aside?: ReactNode
  icon?: ReactNode
  /** One line under the title: what the card sets. */
  description?: ReactNode
}) {
  return (
    <div className={description ? 'mb-5' : 'mb-3'}>
      <div className="flex items-center gap-3">
        {icon}
        <h3 className="m-0 min-w-0 flex-1 text-base leading-6 font-medium tracking-[.15px] break-words">{children}</h3>
        {aside}
      </div>
      {description && <p className="m-0 mt-1 max-w-[80ch] text-sm text-on-surface-variant">{description}</p>}
    </div>
  )
}

type ButtonProps = {
  children: ReactNode
  onClick?: () => void
  disabled?: boolean
  type?: 'submit' | 'button'
  icon?: IconName
  className?: string
  to?: string
}

function ButtonBase({
  children,
  onClick,
  disabled,
  type = 'button',
  icon,
  className,
  to,
  look,
}: ButtonProps & { look: string }) {
  const cls = `state-layer inline-flex h-10 shrink-0 items-center justify-center gap-2 rounded-[var(--radius-md3-full)] text-sm font-medium tracking-[.1px] whitespace-nowrap no-underline disabled:pointer-events-none disabled:opacity-40 ${look} ${className ?? ''}`
  const inner = (
    <>
      {icon && <Icon name={icon} className="-ml-1 size-[18px]" />}
      {children}
    </>
  )
  if (to !== undefined)
    return (
      <Link to={to} className={cls}>
        {inner}
      </Link>
    )
  return (
    <button type={type} onClick={onClick} disabled={disabled} className={cls}>
      {inner}
    </button>
  )
}

export const FilledButton = (p: ButtonProps) => <ButtonBase {...p} look="bg-primary px-6 text-on-primary hover:shadow" />
export const TonalButton = (p: ButtonProps) => (
  <ButtonBase {...p} look="bg-secondary-container px-6 text-on-secondary-container" />
)
export const OutlinedButton = (p: ButtonProps) => (
  <ButtonBase {...p} look="border border-outline px-6 text-primary" />
)
export const TextButton = (p: ButtonProps) => <ButtonBase {...p} look="px-3 text-primary" />
export const DangerButton = (p: ButtonProps) => <ButtonBase {...p} look="bg-error px-6 text-on-error" />

export function IconButton({
  icon,
  label,
  onClick,
  to,
  href,
  tone,
  pressed,
}: {
  icon: IconName
  label: string
  onClick?: () => void
  to?: string
  /** Outside the app, in a new tab. */
  href?: string
  tone?: 'error'
  pressed?: boolean
}) {
  const cls = `state-layer inline-flex size-10 shrink-0 items-center justify-center rounded-full ${
    tone === 'error' ? 'text-error' : pressed ? 'bg-secondary-container text-on-secondary-container' : 'text-on-surface-variant'
  }`
  if (to !== undefined)
    return (
      <Link to={to} className={cls} aria-label={label} title={label}>
        <Icon name={icon} className="size-6" />
      </Link>
    )
  if (href !== undefined)
    return (
      <a href={href} target="_blank" rel="noreferrer" className={cls} aria-label={label} title={label}>
        <Icon name={icon} className="size-6" />
      </a>
    )
  return (
    <button type="button" className={cls} aria-label={label} title={label} onClick={onClick}>
      <Icon name={icon} className="size-6" />
    </button>
  )
}

type Tone = 'ok' | 'warn' | 'bad' | 'accent' | 'plain'

const chipTone: Record<Tone, string> = {
  ok: 'bg-success-container text-on-success-container border-transparent',
  warn: 'bg-warning-container text-on-warning-container border-transparent',
  bad: 'bg-error-container text-on-error-container border-transparent',
  accent: 'bg-primary-container text-on-primary-container border-transparent',
  plain: 'border-outline-variant text-on-surface-variant',
}

export function Chip({
  children,
  tone = 'plain',
  icon,
  mono,
  title,
}: {
  children: ReactNode
  tone?: Tone
  icon?: IconName
  mono?: boolean
  title?: string
}) {
  return (
    <span
      title={title}
      className={`inline-flex h-7 items-center gap-1.5 rounded-[var(--radius-md3-s)] border px-2.5 text-[13px] leading-[18px] whitespace-nowrap ${
        mono ? 'font-mono font-normal' : 'font-medium'
      } ${chipTone[tone]}`}
    >
      {icon && <Icon name={icon} className="size-4" />}
      {children}
    </span>
  )
}

export function Banner({
  children,
  tone = 'info',
  className = '',
}: {
  children: ReactNode
  tone?: 'info' | 'error' | 'warn' | 'ok'
  className?: string
}) {
  const look = {
    info: 'bg-secondary-container text-on-secondary-container',
    error: 'bg-error-container text-on-error-container',
    warn: 'bg-warning-container text-on-warning-container',
    ok: 'bg-success-container text-on-success-container',
  }[tone]
  const icon: IconName = { info: 'info', error: 'fail', warn: 'warn', ok: 'ok' }[tone] as IconName
  return (
    <div role={tone === 'error' ? 'alert' : undefined} className={`flex items-start gap-3 rounded-[var(--radius-md3-m)] px-4 py-3 ${look} ${className}`}>
      <Icon name={icon} className="mt-px size-5" />
      <div className="min-w-0 flex-1 break-words whitespace-pre-line">{children}</div>
    </div>
  )
}

/** M3 filled text field with a floating label. */
export function Field({
  label,
  value,
  onChange,
  help,
  mono,
  type = 'text',
  autoFocus,
  autoComplete = 'off',
  required,
  disabled,
  error,
  name,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  help?: ReactNode
  mono?: boolean
  type?: string
  autoFocus?: boolean
  autoComplete?: string
  required?: boolean
  disabled?: boolean
  error?: string
  name?: string
}) {
  return (
    <label className="mb-5 block">
      <span className="relative block">
        <input
          name={name}
          type={type}
          value={value}
          autoFocus={autoFocus}
          required={required}
          disabled={disabled}
          placeholder=" "
          spellCheck={false}
          autoComplete={autoComplete}
          onChange={(e) => onChange(e.target.value)}
          className={`peer h-14 w-full rounded-t-[var(--radius-md3-xs)] border-0 border-b bg-surface-highest px-4 pt-5 pb-1 text-base text-on-surface outline-none focus:border-b-2 focus:pb-[3px] disabled:opacity-60 ${
            error ? 'border-error focus:border-error' : 'border-on-surface-variant focus:border-primary'
          } ${mono ? 'font-mono text-sm' : ''}`}
        />
        <span
          className={`pointer-events-none absolute top-2 left-4 text-xs transition-all peer-placeholder-shown:top-4 peer-placeholder-shown:text-base peer-focus:top-2 peer-focus:text-xs ${
            error ? 'text-error' : 'text-on-surface-variant peer-focus:text-primary'
          }`}
        >
          {label}
        </span>
      </span>
      {(error || help) && (
        <span className={`block px-4 pt-1 text-xs ${error ? 'text-error' : 'text-on-surface-variant'}`}>{error ?? help}</span>
      )}
    </label>
  )
}

export function Switch({
  checked,
  onChange,
  label,
  description,
  disabled,
}: {
  checked: boolean
  onChange: (v: boolean) => void
  label: string
  description?: string
  disabled?: boolean
}) {
  return (
    <label className={`flex cursor-pointer items-center gap-4 py-3 ${disabled ? 'opacity-60' : ''}`}>
      <span className="min-w-0 flex-1">
        <span className="block text-sm text-on-surface">{label}</span>
        {description && <span className="block text-xs text-on-surface-variant">{description}</span>}
      </span>
      <input
        type="checkbox"
        role="switch"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
        className="peer sr-only"
      />
      <span
        aria-hidden="true"
        className={`relative h-8 w-[52px] shrink-0 rounded-full border-2 transition-colors peer-focus-visible:outline-3 peer-focus-visible:outline-offset-2 peer-focus-visible:outline-primary ${
          checked ? 'border-primary bg-primary' : 'border-outline bg-surface-highest'
        }`}
      >
        <span
          className={`absolute rounded-full transition-all ${
            checked ? 'top-0.5 left-[22px] size-6 bg-on-primary' : 'top-1.5 left-1.5 size-4 bg-outline'
          }`}
        />
      </span>
    </label>
  )
}

export function Spinner({ label = 'Loading' }: { label?: string }) {
  return (
    <div className="flex items-center gap-3 py-8 text-on-surface-variant" role="status">
      <span className="size-5 animate-spin rounded-full border-2 border-outline-variant border-t-primary" />
      {label}…
    </div>
  )
}

export function Empty({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-4 rounded-[var(--radius-md3-l)] bg-surface-low px-6 py-12 text-center text-on-surface-variant">
      <div className="max-w-[60ch]">{children}</div>
      {action}
    </div>
  )
}

/** The page's own heading, under the top bar's title: what this view is,
 * and its actions on the right. */
export function PageHeader({
  title,
  subtitle,
  actions,
}: {
  title?: ReactNode
  subtitle?: ReactNode
  actions?: ReactNode
}) {
  return (
    <div className="mb-6 flex flex-wrap items-center gap-x-4 gap-y-3">
      <div className="min-w-0 flex-[1_1_320px]">
        {title && <h2 className="m-0 text-lg leading-7 font-medium break-words">{title}</h2>}
        {subtitle && <p className="m-0 mt-0.5 max-w-[80ch] text-on-surface-variant">{subtitle}</p>}
      </div>
      {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  )
}

/* Segmented and SubNav: from claudication's primitives, unchanged. */

/**
 * A segmented control: one bordered group, divided into options.
 *
 * The group carries the boundary rather than each option, which is what keeps a
 * row of three from looking like three separate buttons — and means the
 * unselected options are still visibly part of a control at rest.
 */
export function Segmented<T extends string>({
  options,
  value,
  onChange,
  label,
}: {
  options: { id: T; label: string; content: ReactNode }[]
  value: T
  onChange: (id: T) => void
  label: string
}) {
  return (
    <div
      role="radiogroup"
      aria-label={label}
      className="inline-flex overflow-hidden rounded-[var(--radius-md3-full)] border border-outline"
    >
      {options.map((o, i) => (
        <button
          key={o.id}
          type="button"
          role="radio"
          aria-checked={value === o.id}
          title={o.label}
          onClick={() => onChange(o.id)}
          className={`state-layer grid h-8 min-w-8 place-items-center px-3 text-xs font-medium ${
            i > 0 ? 'border-l border-outline' : ''
          } ${
            value === o.id
              ? 'bg-secondary-container text-on-secondary-container'
              : 'text-on-surface-variant'
          }`}
        >
          {o.content}
        </button>
      ))}
    </div>
  )
}

/**
 * A secondary tab bar, for choosing which view of one screen to look at.
 *
 * A smaller sibling of the app's own nav rather than a second copy of it: the
 * same underline, but two thirds the type, half the padding and a thinner
 * marker, so it reads as subordinate to the tab that got you here instead of
 * competing with it.
 *
 * Buttons rather than links, because this picks a view inside a screen and the
 * hash already belongs to the screen.
 *
 * `aside` rides at the right of the same rule — an action that belongs to the
 * selected view, with the border still running the full width behind it.
 */
export function SubNav<T extends string>({
  options,
  value,
  onChange,
  label,
  aside,
}: {
  options: { id: T; label: string }[]
  value: T
  onChange: (id: T) => void
  label: string
  aside?: ReactNode
}) {
  return (
    <div className="-mx-1 overflow-x-auto px-1">
      <div
        role="tablist"
        aria-label={label}
        className="flex w-full min-w-max items-center gap-1 border-b border-outline-variant"
      >
        {options.map((o) => (
          <button
            key={o.id}
            type="button"
            role="tab"
            aria-selected={value === o.id}
            onClick={() => onChange(o.id)}
            // 14px, not 12. These are the primary navigation of the screen
            // they sit on — the thing you read to decide where to go — and at
            // text-xs they were set smaller than the table rows underneath
            // them, which inverts the hierarchy: the labels mattered more and
            // looked like a footnote.
            className={`state-layer relative rounded-t-[var(--radius-md3-s)] px-3.5 py-2.5 text-sm font-medium whitespace-nowrap ${
              value === o.id ? 'text-primary' : 'text-on-surface-variant'
            }`}
          >
            {o.label}
            {value === o.id && (
              <span className="absolute inset-x-1 bottom-0 h-[2px] rounded-t-full bg-primary" />
            )}
          </button>
        ))}
        {aside !== undefined && <div className="ml-auto pb-1 pl-4">{aside}</div>}
      </div>
    </div>
  )
}

/** A modal dialog: Escape and a click on the scrim close it. */
export function Dialog({
  title,
  children,
  actions,
  onClose,
  tone,
  wide,
}: {
  title: string
  children: ReactNode
  actions: ReactNode
  onClose: () => void
  tone?: 'danger'
  wide?: boolean
}) {
  const panel = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    // A field that asked for focus keeps it; otherwise the main action has it.
    if (!panel.current?.contains(document.activeElement)) panel.current?.querySelector<HTMLElement>('button:last-of-type')?.focus()
    const key = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    document.addEventListener('keydown', key)
    return () => {
      document.removeEventListener('keydown', key)
      prev?.focus()
    }
  }, [onClose])
  return createPortal(
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/30 p-6 [animation:fade_150ms]" onMouseDown={onClose}>
      <div
        ref={panel}
        role="alertdialog"
        aria-modal="true"
        aria-label={title}
        onMouseDown={(e) => e.stopPropagation()}
        className={`w-full ${wide ? 'max-w-[720px]' : 'max-w-[420px]'} max-h-[90dvh] overflow-y-auto rounded-[var(--radius-md3-xl)] bg-surface-high p-6 shadow-xl [animation:rise_200ms_cubic-bezier(.2,0,0,1)]`}
      >
        <h2 className={`m-0 mb-4 break-all text-2xl font-normal ${tone === 'danger' ? 'text-error' : ''}`}>{title}</h2>
        <div className="text-on-surface-variant">{children}</div>
        <div className="mt-6 flex flex-wrap justify-end gap-2">{actions}</div>
      </div>
    </div>,
    document.body,
  )
}

/** confirm-and-run: a dialog whose action may fail and say why. */
export function useConfirm() {
  const [state, setState] = useState<null | {
    title: string
    body: ReactNode
    action: string
    run: () => Promise<void>
  }>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const close = useCallback(() => {
    setState(null)
    setError('')
  }, [])
  const node = state && (
    <Dialog
      title={state.title}
      tone="danger"
      onClose={close}
      actions={
        <>
          <TextButton onClick={close}>Cancel</TextButton>
          <DangerButton
            icon="delete"
            disabled={busy}
            onClick={async () => {
              setBusy(true)
              try {
                await state.run()
                close()
              } catch (e) {
                setError(e instanceof Error ? e.message : String(e))
              } finally {
                setBusy(false)
              }
            }}
          >
            {state.action}
          </DangerButton>
        </>
      }
    >
      {state.body}
      {error && (
        <Banner tone="error" className="mt-4">
          {error}
        </Banner>
      )}
    </Dialog>
  )
  return { ask: setState, node }
}

/* Snackbars: a short confirmation of something that already happened. */

type Snack = { id: number; text: string; tone: 'info' | 'error' }
const SnackContext = createContext<(text: string, tone?: 'info' | 'error') => void>(() => {})

export function SnackProvider({ children }: { children: ReactNode }) {
  const [snacks, setSnacks] = useState<Snack[]>([])
  const next = useRef(0)
  const show = useCallback((text: string, tone: 'info' | 'error' = 'info') => {
    const id = ++next.current
    setSnacks([{ id, text, tone }])
    window.setTimeout(() => setSnacks((s) => s.filter((x) => x.id !== id)), tone === 'error' ? 8000 : 4000)
  }, [])
  return (
    <SnackContext.Provider value={show}>
      {children}
      <div className="pointer-events-none fixed inset-x-4 bottom-6 z-50 flex flex-col items-center gap-2" aria-live="polite">
        {snacks.map((s) => (
          <div
            key={s.id}
            role="status"
            className={`pointer-events-auto flex w-full max-w-[560px] items-center gap-3 rounded-[var(--radius-md3-xs)] px-4 py-3.5 shadow-lg [animation:rise_220ms_cubic-bezier(.2,0,0,1)] ${
              s.tone === 'error' ? 'bg-error-container text-on-error-container' : 'bg-inverse-surface text-inverse-on-surface'
            }`}
          >
            <span className="min-w-0 flex-1 break-words">{s.text}</span>
            <button
              type="button"
              className="shrink-0 font-medium text-inverse-primary"
              onClick={() => setSnacks((all) => all.filter((x) => x.id !== s.id))}
            >
              Dismiss
            </button>
          </div>
        ))}
      </div>
    </SnackContext.Provider>
  )
}

export const useSnack = () => useContext(SnackContext)

/** A domain name that may wrap, but only after a dot. */
export function DomainName({ name }: { name: string }) {
  const parts = name.split('.')
  return (
    <>
      {parts.map((p, i) => (
        <span key={i}>
          {p}
          {i < parts.length - 1 && (
            <>
              .<wbr />
            </>
          )}
        </span>
      ))}
    </>
  )
}

/* Loading data. */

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
 * Load data, again when deps change, and in the background whenever a topic
 * it reads changes. A background read keeps what is on screen: it never
 * shows a spinner, and a failure leaves the last good data.
 */
/**
 * What each read last returned, by the read (its source) and its arguments:
 * a screen opened again shows it at once, and reads afresh behind it,
 * rather than a spinner for every move between sections.
 */
const lastRead = new Map<string, unknown>()

/** Forget every read: on signing out, nothing of the session is kept. */
export function forgetReads() {
  lastRead.clear()
}

export function useLoad<T>(load: (background: boolean) => Promise<T>, deps: unknown[] = [], on?: readonly Topic[]) {
  const key = load.toString() + JSON.stringify(deps)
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
      .current(cached !== undefined)
      .then((d) => {
        lastRead.set(k, d)
        if (gen.current === mine) {
          setData(d)
          setError('')
          setStale(false)
        }
      })
      .catch((e: unknown) => gen.current === mine && setError(e instanceof Error ? e.message : String(e)))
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
      const d = await loadRef.current(true)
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

/** Whether the live stream is up, for the header's indicator. */
export function useLive() {
  const [live, setLive] = useState(liveStream.live)
  useEffect(() => liveStream.watch(setLive), [])
  return live
}

export function fmtDay(iso: string | null | undefined) {
  return iso ? iso.slice(0, 10) : ''
}

/*
 * A row or card that is one link: its title is the link, stretched over the
 * whole of it, and the controls inside sit above the stretch so they stay
 * their own. Nesting the controls inside an <a> would be invalid HTML.
 */
export const STRETCHED = "after:absolute after:inset-0 after:rounded-[inherit] after:content-['']"
export const ABOVE = 'relative z-10'

/*
 * One look for every list of things (sites, certificates, DNS names,
 * forwarders): a filled group of rows, each a round mark, a title that
 * opens it, a line under it, chips, and its actions at the end.
 */

export type MarkTone = 'primary' | 'ok' | 'warn' | 'bad' | 'plain'

const markTone: Record<MarkTone, string> = {
  primary: 'bg-primary-container text-on-primary-container',
  ok: 'bg-success-container text-on-success-container',
  warn: 'bg-warning-container text-on-warning-container',
  bad: 'bg-error-container text-on-error-container',
  plain: 'bg-surface-highest text-on-surface-variant',
}

/** The round mark at the start of a row or a card title. */
export function Avatar({ icon, tone = 'primary' }: { icon: IconName; tone?: MarkTone }) {
  return (
    <span className={`flex size-10 shrink-0 items-center justify-center rounded-full ${markTone[tone]}`}>
      <Icon name={icon} />
    </span>
  )
}

/**
 * Material 3's segmented list: each row its own surface, two pixels apart,
 * the group rounded large at its ends and small between rows. No divider
 * lines: the gaps are the dividers.
 */
/**
 * On a page that fits the window (Shell's fit pages): the part that grows,
 * filling the height left and scrolling within. Never under 12rem: on a
 * short window the page scrolls instead.
 */
export function Scroll({ children }: { children: ReactNode }) {
  return <div className="-mx-1 min-h-[12rem] flex-1 overflow-y-auto px-1 pb-1">{children}</div>
}

export function List({ children }: { children: ReactNode }) {
  return <ul className="m-0 flex list-none flex-col gap-0.5 p-0">{children}</ul>
}

export function ListRow({
  icon,
  tone,
  title,
  to,
  sub,
  chips,
  actions,
}: {
  icon: IconName
  tone?: MarkTone
  title: ReactNode
  /** Where the row leads: the whole row is the link. */
  to?: string
  sub?: ReactNode
  chips?: ReactNode
  actions?: ReactNode
}) {
  return (
    <li
      className={`relative flex min-h-[72px] items-center gap-4 rounded-[var(--radius-md3-xs)] bg-surface-container py-3 pr-3 pl-4 transition-colors first:rounded-t-[var(--radius-md3-l)] last:rounded-b-[var(--radius-md3-l)] ${
        to ? 'hover:bg-surface-high' : ''
      }`}
    >
      <span className="max-sm:hidden">
        <Avatar icon={icon} tone={tone} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-x-2 text-base break-all">
          {to ? (
            <Link to={to} className={`font-medium text-on-surface no-underline ${STRETCHED}`}>
              {title}
            </Link>
          ) : (
            <span className="font-medium text-on-surface">{title}</span>
          )}
        </div>
        {sub && <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-on-surface-variant">{sub}</div>}
        {chips && <div className="mt-2 flex flex-wrap gap-1.5">{chips}</div>}
      </div>
      {(actions || to) && (
        <div className={`flex shrink-0 items-center ${ABOVE}`}>
          {actions}
          {to && <Icon name="chevron" className="mx-2 size-5 text-on-surface-variant" />}
        </div>
      )}
    </li>
  )
}

/** A heading inside a page, above a list or a group of cards. */
export function SectionTitle({ children, aside }: { children: ReactNode; aside?: ReactNode }) {
  return (
    <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
      <h3 className="m-0 text-base font-medium">{children}</h3>
      {aside}
    </div>
  )
}

/** The search box every list has. */
export function SearchField({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <label className="flex h-12 max-w-md min-w-[220px] flex-1 items-center gap-3 rounded-full bg-surface-high px-4 has-[:focus-visible]:outline-3 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-primary">
      <Icon name="search" className="size-5 text-on-surface-variant" />
      <input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        aria-label="Search"
        className="min-w-0 flex-1 bg-transparent text-base text-on-surface outline-none placeholder:text-on-surface-variant"
      />
    </label>
  )
}

/**
 * A list of short values (names, addresses, CIDRs): what is in it, as
 * removable rows, then a field and an Add button for one more. Enter adds
 * too; several pasted at once, separated by spaces or commas, are each
 * added. What is still in the field when the form is saved is added then.
 */
export function ListField({
  label,
  values,
  onChange,
  help,
  placeholder,
  empty,
  validate,
  disabled,
}: {
  label: string
  values: string[]
  onChange: (v: string[]) => void
  help?: ReactNode
  placeholder?: string
  /** Shown when the list is empty. */
  empty?: ReactNode
  /** Why a value can't be added, or '' when it can. */
  validate?: (v: string) => string
  disabled?: boolean
}) {
  const [draft, setDraft] = useState('')
  const [error, setError] = useState('')
  const add = () => {
    const more = draft
      .split(/[\s,]+/)
      .map((x) => x.trim())
      .filter((x) => x !== '')
    if (more.length === 0) return
    for (const m of more) {
      const why = validate?.(m) ?? ''
      if (why !== '') {
        setError(why)
        return
      }
      if (values.includes(m)) {
        setError(`${m} is already in the list.`)
        return
      }
    }
    onChange([...values, ...more])
    setDraft('')
    setError('')
  }
  return (
    <div className="mb-5">
      <div className="mb-1.5 text-sm font-medium text-on-surface">{label}</div>
      {values.length === 0 ? (
        empty && <p className="m-0 mb-2 text-sm text-on-surface-variant">{empty}</p>
      ) : (
        <ul className="m-0 mb-2 flex list-none flex-col gap-0.5 p-0">
          {values.map((v) => (
            <li
              key={v}
              className="flex items-center gap-3 rounded-[var(--radius-md3-xs)] bg-surface-lowest py-1 pr-1 pl-4 first:rounded-t-[var(--radius-md3-m)] last:rounded-b-[var(--radius-md3-m)]"
            >
              <span className="min-w-0 flex-1 font-mono text-sm break-all text-on-surface">{v}</span>
              {!disabled && <IconButton icon="close" label={`Remove ${v}`} onClick={() => onChange(values.filter((x) => x !== v))} />}
            </li>
          ))}
        </ul>
      )}
      {!disabled && (
        <div className="flex items-start gap-2">
          <label className="min-w-0 flex-1">
            <input
              value={draft}
              aria-label={label}
              placeholder={placeholder}
              spellCheck={false}
              onChange={(e) => {
                setDraft(e.target.value)
                setError('')
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  add()
                }
              }}
              onBlur={() => draft.trim() !== '' && add()}
              className={`h-10 w-full rounded-[var(--radius-md3-xs)] border bg-surface-highest px-3 font-mono text-sm text-on-surface outline-none placeholder:font-sans placeholder:text-on-surface-variant focus:border-2 focus:px-[11px] ${
                error ? 'border-error' : 'border-outline-variant focus:border-primary'
              }`}
            />
          </label>
          <TonalButton icon="add" onClick={add} disabled={draft.trim() === ''}>
            Add
          </TonalButton>
        </div>
      )}
      {(error || help) && <span className={`block pt-1 text-xs ${error ? 'text-error' : 'text-on-surface-variant'}`}>{error || help}</span>}
    </div>
  )
}

/** A choice among a few, as an M3 select over the filled field look. */
export function SelectField<T extends string>({
  label,
  value,
  onChange,
  options,
  help,
}: {
  label: string
  value: T
  onChange: (v: T) => void
  options: { id: T; label: string }[]
  help?: ReactNode
}) {
  return (
    <label className="mb-5 block">
      <span className="relative block">
        <select
          value={value}
          onChange={(e) => onChange(e.target.value as T)}
          className="h-14 w-full cursor-pointer appearance-none rounded-t-[var(--radius-md3-xs)] border-0 border-b border-on-surface-variant bg-surface-highest px-4 pt-5 pb-1 text-base text-on-surface outline-none focus:border-b-2 focus:border-primary"
        >
          {options.map((o) => (
            <option key={o.id} value={o.id}>
              {o.label}
            </option>
          ))}
        </select>
        <span className="pointer-events-none absolute top-2 left-4 text-xs text-on-surface-variant">{label}</span>
        <Icon name="chevron" className="pointer-events-none absolute top-4 right-3 size-5 rotate-90 text-on-surface-variant" />
      </span>
      {help && <span className="block px-4 pt-1 text-xs text-on-surface-variant">{help}</span>}
    </label>
  )
}
