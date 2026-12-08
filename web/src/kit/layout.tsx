import { type ReactNode } from 'react'
import { Icon, type IconName } from '../icons'
import { Link } from '../router'
import { Avatar, type MarkTone } from './display'

/* Material 3 primitives shared by every page: cards, headings, lists. */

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

/** A heading inside a page, above a list or a group of cards. */
export function SectionTitle({ children, aside }: { children: ReactNode; aside?: ReactNode }) {
  return (
    <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
      <h3 className="m-0 text-base font-medium">{children}</h3>
      {aside}
    </div>
  )
}

/*
 * A row or card that is one link: its title is the link, stretched over the
 * whole of it, and the controls inside sit above the stretch so they stay
 * their own. Nesting the controls inside an <a> would be invalid HTML.
 */
export const STRETCHED = "after:absolute after:inset-0 after:rounded-[inherit] after:content-['']"
export const ABOVE = 'relative z-10'

/**
 * On a page that fits the window (Shell's fit pages): the part that grows,
 * filling the height left and scrolling within. Never under 12rem: on a
 * short window the page scrolls instead.
 */
export function Scroll({ children }: { children: ReactNode }) {
  return <div className="-mx-1 min-h-[12rem] flex-1 overflow-y-auto px-1 pb-1">{children}</div>
}

/*
 * One look for every list of things (sites, certificates, DNS names,
 * forwarders): a filled group of rows, each a round mark, a title that
 * opens it, a line under it, chips, and its actions at the end.
 */

/**
 * Material 3's segmented list: each row its own surface, two pixels apart,
 * the group rounded large at its ends and small between rows. No divider
 * lines: the gaps are the dividers.
 */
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
