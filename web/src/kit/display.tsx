import { type CSSProperties, type ReactNode } from 'react'
import { Icon, type IconName } from '../icons'
import { Link } from '../router'

/* What shows a state: chips, banners, the round marks, and the waiting and empty states. */

/**
 * One set of colours for every tone, whatever carries it (a chip, a banner,
 * a round mark): the containers of the theme's roles. `fail` is the loud
 * one, the error colour itself, for a check that is failing now.
 */
export const toneLook = {
  ok: 'bg-success-container text-on-success-container',
  warn: 'bg-warning-container text-on-warning-container',
  bad: 'bg-error-container text-on-error-container',
  fail: 'bg-error text-on-error',
  accent: 'bg-primary-container text-on-primary-container',
  info: 'bg-secondary-container text-on-secondary-container',
  plain: 'bg-surface-highest text-on-surface-variant',
} as const

type Tone = 'ok' | 'warn' | 'bad' | 'accent' | 'plain'

/**
 * A short fact, in a tone. With `to` it is a link to where the fact is
 * dealt with; with `onRemove`, a button that takes it away (a filter).
 */
export function Chip({
  children,
  tone = 'plain',
  icon,
  mono,
  title,
  to,
  onRemove,
}: {
  children: ReactNode
  tone?: Tone
  icon?: IconName
  mono?: boolean
  title?: string
  to?: string
  onRemove?: () => void
}) {
  const cls = `inline-flex h-7 items-center gap-1.5 rounded-[var(--radius-md3-s)] border px-2.5 text-[13px] leading-[18px] whitespace-nowrap ${
    mono ? 'font-mono font-normal' : 'font-medium'
  } ${tone === 'plain' ? 'border-outline-variant text-on-surface-variant' : `border-transparent ${toneLook[tone]}`}`
  const inner = (
    <>
      {icon && <Icon name={icon} className="size-4" />}
      {children}
    </>
  )
  if (to !== undefined)
    return (
      <Link to={to} title={title} className={`state-layer no-underline ${cls}`}>
        {inner}
        <Icon name="chevron" className="size-4" />
      </Link>
    )
  if (onRemove !== undefined)
    return (
      <button type="button" onClick={onRemove} title={title} className={`state-layer cursor-pointer bg-transparent ${cls}`}>
        {inner}
        <Icon name="close" className="size-4" />
      </button>
    )
  return (
    <span title={title} className={cls}>
      {inner}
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
  const look = toneLook[tone === 'error' ? 'bad' : tone]
  const icon: IconName = { info: 'info', error: 'fail', warn: 'warn', ok: 'ok' }[tone] as IconName
  return (
    <div role={tone === 'error' ? 'alert' : undefined} className={`flex items-start gap-3 rounded-[var(--radius-md3-m)] px-4 py-3 ${look} ${className}`}>
      <Icon name={icon} className="mt-px size-5" />
      <div className="min-w-0 flex-1 break-words whitespace-pre-line">{children}</div>
    </div>
  )
}

export type MarkTone = 'primary' | 'ok' | 'warn' | 'bad' | 'fail' | 'plain'

/** The mark's size and its icon's. */
const markSize = {
  sm: ['size-9', 'size-5'],
  md: ['size-10', 'size-5'],
  lg: ['size-14', 'size-7'],
}

/** The round mark at the start of a row, a card title or a status. */
export function Avatar({ icon, tone = 'primary', size = 'md' }: { icon: IconName; tone?: MarkTone; size?: keyof typeof markSize }) {
  return (
    <span className={`flex shrink-0 items-center justify-center rounded-full ${markSize[size][0]} ${toneLook[tone === 'primary' ? 'accent' : tone]}`}>
      <Icon name={icon} className={markSize[size][1]} />
    </span>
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

/** A name in a sentence of muted text, in the text's full colour. */
export function Strong({ children }: { children: ReactNode }) {
  return <strong className="text-on-surface">{children}</strong>
}

/**
 * Labels and their values, a line each (a definition list), the labels in a
 * column of labelWidth beside the values from the sm breakpoint up.
 */
export function Facts({ children, labelWidth = '12rem' }: { children: ReactNode; labelWidth?: string }) {
  return (
    <dl className="m-0" style={{ '--fact-label': labelWidth } as CSSProperties}>
      {children}
    </dl>
  )
}

/** One line of Facts. */
export function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid gap-x-6 gap-y-0.5 border-outline-variant py-2.5 sm:grid-cols-[var(--fact-label)_1fr] [&+&]:border-t">
      <dt className="text-sm text-on-surface-variant">{label}</dt>
      <dd className="m-0 min-w-0 break-words text-on-surface">{children}</dd>
    </div>
  )
}

export type StatTone = 'ok' | 'warn' | 'bad'

/**
 * How a tile looks, by size and tone. A large tile (the summary's) is
 * filled with its tone's container; a small one (a figure among others in
 * a card, a check) stays light, and its tone colours its icon, and for bad
 * its value and its edge.
 */
const tileLook = {
  lg: {
    box: 'gap-1 px-5 py-4',
    label: 'gap-2 font-medium',
    value: 'text-[32px] leading-10',
    plain: 'bg-surface-low',
    tone: { ok: toneLook.ok, warn: toneLook.warn, bad: toneLook.bad },
  },
  sm: {
    box: 'gap-0.5 px-4 py-3',
    label: 'gap-1.5 text-xs font-medium',
    value: 'text-xl leading-7',
    plain: 'bg-surface-lowest',
    tone: {
      ok: 'bg-surface-lowest',
      warn: 'bg-warning-container/60',
      bad: 'bg-error-container/60 shadow-[inset_0_0_0_1px_var(--color-error)]',
    },
  },
} as const

const tileIconTone = { ok: 'text-success', warn: 'text-warning', bad: 'text-error' } as const

/**
 * One figure or state with its label, and a hint under it: the summary's
 * big tiles (lg), a card's figures and a site's checks (sm). With `to` the
 * whole tile is a link to where it is dealt with. Put them in a TileGrid.
 */
export function StatTile({
  label,
  value,
  hint,
  icon,
  tone,
  to,
  size = 'sm',
  sentence,
}: {
  label: ReactNode
  value: ReactNode
  hint?: ReactNode
  icon?: IconName
  tone?: StatTone
  to?: string
  size?: 'lg' | 'sm'
  /** The value is a sentence (a check's result), not a figure: body text size. */
  sentence?: boolean
}) {
  const l = tileLook[size]
  // A filled tile's text is its container's colour, softened; a light one's
  // is the muted variant.
  const muted = size === 'lg' && tone ? 'opacity-85' : 'text-on-surface-variant'
  const body = (
    <>
      <span className={`flex items-center ${l.label} ${muted}`}>
        {icon && <Icon name={icon} className={size === 'sm' ? `size-4 ${tone ? tileIconTone[tone] : ''}` : 'size-5'} />}
        {label}
      </span>
      <span className={`break-words tabular-nums ${sentence ? 'text-sm leading-5' : l.value} ${size === 'sm' ? (tone === 'bad' ? 'text-error' : 'text-on-surface') : ''}`}>{value}</span>
      {hint !== undefined && <span className={`text-xs break-words ${muted}`}>{hint}</span>}
    </>
  )
  const cls = `flex min-w-0 flex-col rounded-[var(--radius-md3-l)] ${l.box} ${tone ? l.tone[tone] : l.plain}`
  return to ? (
    <Link to={to} className={`state-layer text-inherit no-underline ${cls}`}>
      {body}
    </Link>
  ) : (
    <div className={cls}>{body}</div>
  )
}

/** StatTiles side by side, as many to a row as fit. */
export function TileGrid({ children, className = '' }: { children: ReactNode; className?: string }) {
  return <div className={`grid grid-cols-[repeat(auto-fit,minmax(200px,1fr))] gap-3 ${className}`}>{children}</div>
}
