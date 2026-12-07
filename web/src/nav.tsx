import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { api } from './api'
import { Icon } from './icons'
import { follow } from './router'
import { SECTION_LINKS, dnsHref, pathOf, type NavLevel, type NavLink, type Siblings } from './route'

/*
 * The app's navigation, after claudication's: one trail across the top and
 * one rail beside the page, both read off the path, both plain links.
 */

function HomeMark() {
  return (
    <svg viewBox="0 0 24 24" aria-hidden className="block size-5 fill-current">
      <path d="M10 20v-6h4v6h5v-8h3L12 3 2 12h3v8z" />
    </svg>
  )
}

/**
 * What a crumb's menu offers: the sections, or every site or certificate on
 * the page of theirs the trail is on. Read each time the menu opens, so it
 * is current.
 */
async function siblingsOf(s: Siblings): Promise<NavLink[]> {
  if (s.kind === 'sections') return SECTION_LINKS
  if (s.kind === 'pages') return s.links
  if (s.kind === 'servers' || s.kind === 'groups') {
    const d = await api.dns()
    if (s.kind === 'servers') return d.servers.map((x) => ({ href: dnsHref('servers', x.name), label: x.name }))
    return d.groups.map((g) => ({ href: dnsHref('groups', g.name), label: g.name }))
  }
  const { kind, page } = s
  const at = (name: string) => (page !== undefined ? pathOf(kind, name, page) : pathOf(kind, name))
  if (s.kind === 'sites') {
    const { sites } = await api.sites()
    return sites.map((x) => ({ href: at(x.name), label: x.name }))
  }
  const certs = await api.certificates()
  return certs.map((c) => ({ href: at(c.name), label: c.name }))
}

const what = (s: Siblings) => (s.kind === 'pages' ? 'pages' : s.kind === 'servers' ? 'DNS servers' : s.kind === 'groups' ? 'record groups' : s.kind)

/**
 * Where this page sits in the tree: every level above it a link, and beside
 * a section, a site, a certificate or a page, a ▾ that lists the places next
 * to it, to go across without going up first.
 */
export function Breadcrumbs({ trail }: { trail: NavLink[] }) {
  return (
    <nav
      aria-label="Breadcrumb"
      className="min-w-0 overflow-x-auto rounded-[var(--radius-md3-full)] bg-primary-container p-1 text-on-primary-container"
    >
      <ol className="m-0 flex min-w-max list-none items-center gap-0.5 p-0 text-sm">
        {trail.map((c, i) => (
          <li key={c.href + i} className="flex items-center gap-0.5">
            {i > 0 && <Icon name="chevron" className="size-4 shrink-0 opacity-35" />}
            <Crumb crumb={c} first={i === 0} last={i === trail.length - 1} />
          </li>
        ))}
      </ol>
    </nav>
  )
}

function Crumb({ crumb: c, first, last }: { crumb: NavLink; first: boolean; last: boolean }) {
  const anchor = useRef<HTMLSpanElement>(null)
  const [open, setOpen] = useState(false)
  const icon = first ? undefined : c.icon
  const close = useCallback(() => setOpen(false), [])
  return (
    <span
      ref={anchor}
      className={`flex items-center rounded-[var(--radius-md3-full)] ${last ? 'bg-surface-lowest text-on-surface shadow-sm' : ''} ${
        open ? 'bg-on-primary-container/10' : ''
      }`}
    >
      <a
        href={c.href}
        onClick={follow(c.href)}
        aria-current={last ? 'page' : undefined}
        aria-label={first ? c.label : undefined}
        title={first ? c.label : undefined}
        className={`state-layer flex items-center gap-1.5 rounded-[var(--radius-md3-full)] py-1.5 font-medium text-inherit no-underline ${
          first ? 'px-2' : icon ? 'pl-2.5' : 'pl-3'
        } ${first ? '' : c.siblings ? 'pr-1.5' : 'pr-3'} ${last ? 'max-w-[40ch]' : 'max-w-[32ch]'}`}
      >
        {first ? (
          <HomeMark />
        ) : (
          <>
            {icon && <Icon name={icon} className="size-4 shrink-0" />}
            <span className="truncate">{c.label}</span>
          </>
        )}
      </a>
      {c.siblings && (
        <>
          <button
            type="button"
            aria-haspopup="menu"
            aria-expanded={open}
            aria-label={`Other ${what(c.siblings)}`}
            title={open ? undefined : `Go to another of the ${what(c.siblings)}`}
            onClick={() => setOpen((o) => !o)}
            className="state-layer mr-1 grid size-6 shrink-0 cursor-pointer place-items-center rounded-full border-0 bg-on-primary-container/12 p-0 text-inherit"
          >
            <svg viewBox="0 0 24 24" aria-hidden className={`size-4 fill-current transition-transform ${open ? 'rotate-180' : ''}`}>
              <path d="M7.41 8.59 12 13.17l4.59-4.58L18 10l-6 6-6-6 1.41-1.41z" />
            </svg>
          </button>
          {open && <Menu anchor={anchor} crumb={c} siblings={c.siblings} onClose={close} />}
        </>
      )}
    </span>
  )
}

/**
 * The crumb's menu, in a portal: the trail scrolls sideways, and a panel
 * inside it would be clipped. Placed under the crumb, at least as wide, and
 * closed by a pick, a click elsewhere, Escape, or the page moving.
 */
function Menu({
  anchor,
  crumb,
  siblings,
  onClose,
}: {
  anchor: RefObject<HTMLSpanElement | null>
  crumb: NavLink
  siblings: Siblings
  onClose: () => void
}) {
  const panel = useRef<HTMLDivElement>(null)
  const [at, setAt] = useState<{ top: number; left: number; minWidth: number } | null>(null)
  const [list, setList] = useState<NavLink[] | null>(null)
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    let live = true
    siblingsOf(siblings).then(
      (l) => live && setList(l),
      () => live && setFailed(true),
    )
    return () => {
      live = false
    }
    // Keyed by what the siblings are, not the object, which is new each render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [JSON.stringify(siblings)])

  useLayoutEffect(() => {
    const r = anchor.current?.getBoundingClientRect()
    if (!r) return
    const width = Math.max(r.width, 220)
    setAt({ top: r.bottom + 6, left: Math.max(8, Math.min(r.left, window.innerWidth - width - 8)), minWidth: r.width })
  }, [anchor])

  useEffect(() => {
    const onDown = (e: PointerEvent) => {
      const t = e.target as Node
      if (!panel.current?.contains(t) && !anchor.current?.contains(t)) onClose()
    }
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    document.addEventListener('pointerdown', onDown)
    document.addEventListener('keydown', onKey)
    window.addEventListener('resize', onClose)
    window.addEventListener('popstate', onClose)
    return () => {
      document.removeEventListener('pointerdown', onDown)
      document.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', onClose)
      window.removeEventListener('popstate', onClose)
    }
  }, [anchor, onClose])

  if (at === null) return null
  const kind = what(siblings)
  const isHere = (l: NavLink) =>
    siblings.kind === 'pages' ? l.href === crumb.href : l.href === crumb.href || l.href.startsWith(`${crumb.href}/`) || crumb.href.startsWith(`${l.href}/`)
  const note = (t: string) => <p className="m-0 px-3 py-2 text-xs text-on-surface-variant">{t}</p>
  return createPortal(
    <div
      ref={panel}
      role="menu"
      aria-label={`Other ${kind}`}
      style={{ top: at.top, left: at.left, minWidth: Math.max(at.minWidth, 220) }}
      className="fixed z-50 max-h-[420px] max-w-[min(90vw,28rem)] overflow-y-auto rounded-[var(--radius-md3-l)] bg-surface-high p-1.5 shadow-lg"
    >
      {failed
        ? note(`Could not read the ${kind}.`)
        : list === null
          ? note(`Reading the ${kind}…`)
          : list.length === 0
            ? note(`No ${kind}.`)
            : list.map((l) => {
                const here = isHere(l)
                const icon = l.icon
                return (
                  <a
                    key={l.href}
                    role="menuitem"
                    href={l.href}
                    aria-current={here ? 'page' : undefined}
                    onClick={(e) => {
                      follow(l.href)(e)
                      onClose()
                    }}
                    className={`state-layer flex min-h-10 w-full items-center gap-3 rounded-[var(--radius-md3-m)] px-3 py-2 text-sm no-underline ${
                      here ? 'bg-secondary-container text-on-secondary-container' : 'text-on-surface'
                    }`}
                  >
                    {icon && <Icon name={icon} className="size-5 opacity-70" />}
                    <span className="min-w-0 break-all">{l.label}</span>
                  </a>
                )
              })}
    </div>,
    document.body,
  )
}

function railItem(on: boolean): string {
  return `state-layer flex h-10 shrink-0 items-center rounded-[var(--radius-md3-full)] px-4 text-sm font-medium whitespace-nowrap no-underline ${
    on ? 'bg-primary-container text-on-primary-container' : 'text-on-surface-variant hover:text-on-surface'
  }`
}

/**
 * The choices of the level this page is on, and the way up. Vertical beside
 * the page on a wide screen; a row that scrolls sideways above it on a
 * narrow one.
 */
export function NavRail({ level, row = false }: { level: NavLevel; row?: boolean }) {
  return (
    <nav
      aria-label="Navigation"
      className={`bg-surface-container ${
        row ? 'overflow-x-auto rounded-[var(--radius-md3-full)] p-1' : 'flex flex-col gap-1 rounded-[var(--radius-md3-xl)] p-2'
      }`}
    >
      <ul className={`m-0 flex list-none gap-1 p-0 ${row ? 'min-w-max items-center' : 'flex-col'}`}>
        {level.back !== undefined && (
          <li className={row || level.items.length === 0 ? '' : 'mb-1 border-b border-outline-variant/60 pb-2'}>
            <a
              href={level.back.href}
              onClick={follow(level.back.href)}
              title={`Back to ${level.back.label}`}
              className="state-layer flex h-10 min-w-0 items-center gap-2 rounded-[var(--radius-md3-full)] bg-surface-lowest pr-4 pl-2 text-sm font-medium text-on-surface no-underline"
            >
              <Icon name="back" className="size-5 shrink-0" />
              {level.back.icon && <Icon name={level.back.icon} className="size-4 shrink-0 opacity-70" />}
              <span className={`truncate ${row ? 'max-w-[16ch]' : ''}`}>{level.back.label}</span>
            </a>
          </li>
        )}
        {level.items.map((l) => {
          const on = l.href === level.current
          const icon = l.icon
          return (
            <li key={l.href} className="min-w-0">
              <a
                href={l.href}
                onClick={follow(l.href)}
                aria-current={on ? 'page' : undefined}
                title={l.label}
                className={`${railItem(on)} min-w-0 ${icon ? 'gap-3 pl-3' : ''}`}
              >
                {icon && <Icon name={icon} className="size-5 shrink-0" />}
                <span className="min-w-0 truncate">{l.label}</span>
              </a>
            </li>
          )
        })}
      </ul>
    </nav>
  )
}
