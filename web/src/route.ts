/**
 * The admin UI's page tree, and reading a location against it.
 *
 * Adapted from claudication's web/src/ui/route.ts: the same functions
 * (segments, pathOf, canonical, tabOf, navLevel, trailOf, navigate), with
 * ozone's tree in place of the gateway's:
 *
 *   /                                   the agent's overview
 *   /sites                              the sites
 *   /sites/new                          a new site
 *   /sites/<name>                       one site: its health, and its fields, edited in place
 *   /sites/<name>/logs                  its requests
 *   /sites/<name>/logs/r/<id>           one of them, open over the list
 *   /certificates … the same shape, for certificates
 *   /dns                                servers, record groups, the sites' names
 *   /dns/servers/<name>, /dns/servers/new  one DNS server
 *   /dns/sites                          the built-in internal DNS: one name per site
 *   /dns/groups/<name>                  one group of static records
 *   /logs                               requests and queries, live
 *   /logs/r/<id>                        one of them, open over the list: the
 *                                       link a "Copy link" hands out
 *   /settings                           the agent's own settings: General
 *                                       (who it is, the PROXY protocol sources)
 *   /settings/<page>                    DNS (on or off, where, for whom), the
 *                                       configuration setting by setting, and
 *                                       Diagnostics: every check the agent runs
 *
 * So a link, a bookmark and Back all land on a page. No hash anywhere: every
 * page is a path. Each level's overview is the level itself, reached by its
 * crumb and never listed in the rail, so no level is named twice.
 *
 * Pure: string in, string out, no window (but navigate).
 */

import type { IconName } from './icons'

/** A page in a list of them: its path segment and how the nav names it. */
export type Section = { id: string; label: string }

/** The top-level screens, in the order the rail lists them. */
export const TABS = [
  { id: 'overview', label: 'Overview', icon: 'home' },
  { id: 'sites', label: 'Sites', icon: 'globe' },
  { id: 'certificates', label: 'Certificates', icon: 'cert' },
  { id: 'dns', label: 'DNS', icon: 'dns' },
  { id: 'logs', label: 'Requests', icon: 'requests' },
  { id: 'settings', label: 'Settings', icon: 'settings' },
] as const satisfies readonly (Section & { icon: IconName })[]

/** The glyph each page is led with in the rail and the trail, by its id. */
const PAGE_ICONS: Record<string, IconName> = {
  settings: 'settings',
  logs: 'requests',
  dns: 'dns',
  configuration: 'configuration',
  diagnostics: 'diagnostics',
}

export type Tab = (typeof TABS)[number]['id']

/** A site's pages under /sites/<name>, its overview being that path itself. */
export const SITE_PAGES = [{ id: 'logs', label: 'Requests' }] as const satisfies readonly Section[]

/** A certificate has no pages under it: it is read-only. */
export const CERT_PAGES = [] as const satisfies readonly Section[]

/**
 * The agent's own settings, a page each, after claudication's: /settings
 * itself holds the general ones (who the agent is, the PROXY protocol
 * sources), as a section's overview is the section; then DNS, the
 * configuration (long, read-only) and Diagnostics, read least.
 */
export const SETTINGS_PAGES = [
  { id: 'dns', label: 'DNS' },
  { id: 'configuration', label: 'Configuration' },
  { id: 'diagnostics', label: 'Diagnostics' },
] as const satisfies readonly Section[]

type ItemTab = 'sites' | 'certificates'

/** What DNS lists, each with its own pages under /dns/<kind>/<id>. */
export type DNSKind = 'servers' | 'groups'
const isDNSKind = (x: string | undefined): x is DNSKind => x === 'servers' || x === 'groups'

/** The DNS page searching for a name, in one part of the DNS (internal, external, server:<id>). */
export const dnsSearchHref = (q: string, scope?: string) =>
  '/dns?' + new URLSearchParams(scope ? { q, in: scope } : { q }).toString()

/** Where a DNS server's or a record group's page lives. */
export const dnsHref = (kind: DNSKind, id: string) => pathOf('dns', kind, id)

/** The items' pages, by the screen they are under. */
export function pagesOf(kind: ItemTab): readonly Section[] {
  return kind === 'sites' ? SITE_PAGES : CERT_PAGES
}

/** The path's segments, decoded. A malformed escape is kept as it came. */
export function segments(pathname: string): string[] {
  return pathname
    .split('/')
    .filter((s) => s !== '')
    .map((s) => {
      try {
        return decodeURIComponent(s)
      } catch {
        return s
      }
    })
}

/** A path from segments, each encoded. */
export function pathOf(...parts: string[]): string {
  return '/' + parts.map(encodeURIComponent).join('/')
}

/** The Requests page: the agent's, or with host, a site's. */
export const logsHref = (host?: string) => (host ? pathOf('sites', host, 'logs') : pathOf('logs'))

/** One entry of the log, open over that page. */
export const logEntryHref = (id: string, host?: string) => `${logsHref(host)}/r/${encodeURIComponent(id)}`

/** Where a site's or a certificate's own page lives. */
export const siteHref = (name: string) => pathOf('sites', name)
export const certHref = (name: string) => pathOf('certificates', name)

const known = (list: readonly Section[], id: string | undefined) =>
  id !== undefined && list.some((s) => s.id === id)

/**
 * The page a path means, as its canonical path: itself when it already names
 * a page, completed or moved when it does not. Every unknown part falls back
 * to the nearest page above it rather than to a blank screen. Old addresses
 * (/agent, /checks, /config, a site's checks or DNS) land where their
 * content went.
 */
export function canonical(pathname: string): string {
  const [top, a, b, c, d] = segments(pathname)
  if (top === undefined) return '/'
  switch (top) {
    case 'overview':
      return '/'
    case 'logs':
      return a === 'r' && b !== undefined ? pathOf(top, a, b) : pathOf(top)
    case 'settings':
      return known(SETTINGS_PAGES, a) ? pathOf(top, a!) : pathOf(top)
    // Where these pages were before Settings held them.
    case 'checks':
      return pathOf('settings', 'diagnostics')
    case 'config':
      return a === 'dns' ? pathOf('settings', 'dns') : pathOf('settings', 'configuration')
    case 'agent':
      return pathOf('settings')
    case 'dns':
      if (a === 'sites' || a === 'zones') return pathOf(top, 'sites')
      return isDNSKind(a) && b !== undefined ? pathOf(top, a, b) : pathOf(top)
    case 'sites':
    case 'certificates': {
      if (a === undefined) return pathOf(top)
      if (a === 'new' && top === 'sites') return pathOf(top, 'new')
      if (!known(pagesOf(top), b)) return pathOf(top, a)
      if (b === 'logs' && c === 'r' && d !== undefined) return pathOf(top, a, b, c, d)
      return pathOf(top, a, b!)
    }
  }
  return '/'
}

/** The top-level screen a canonical path is on. */
export function tabOf(pathname: string): Tab {
  const top = segments(pathname)[0]
  return TABS.some((t) => t.id === top) ? (top as Tab) : 'overview'
}

/**
 * The places beside a crumb, which its menu offers: the other sections, the
 * other sites or certificates (on the same page of theirs), or the other
 * pages of the same level, known up front.
 */
export type Siblings =
  | { kind: 'sections' }
  | { kind: ItemTab; page?: string }
  | { kind: DNSKind; page?: undefined }
  | { kind: 'pages'; links: NavLink[] }

/** A place to go: where, what the navigation calls it, and what is beside it. */
export type NavLink = { href: string; label: string; icon?: IconName; siblings?: Siblings }

/**
 * The navigation for one page: the choices on its own level, which one is
 * this page, and the way up a level. Only the last level is listed, so the
 * rail stays a handful of short entries however deep the page is.
 */
export type NavLevel = { back?: NavLink; items: NavLink[]; current: string }

const links = (base: string, list: readonly Section[]): NavLink[] =>
  list.map((s) => ({ href: `${base}/${s.id}`, label: s.label, icon: PAGE_ICONS[s.id] }))

const ROOT: NavLink[] = TABS.filter((t) => t.id !== 'overview').map((t) => ({
  href: `/${t.id}`,
  label: t.label,
  icon: t.icon,
}))

/** Every section, for a section crumb's menu. */
export const SECTION_LINKS: NavLink[] = ROOT.map((l) => ({ ...l, href: canonical(l.href) }))

/** The first step of every trail: the agent's overview, at the root. */
export const ROOT_CRUMB: NavLink = { href: '/', label: 'Overview' }

/** The navigation level of a canonical path. */
export function navLevel(pathname: string): NavLevel {
  const [top, id, page] = segments(pathname)
  if (top === 'settings') {
    // On its overview, no entry: the overview is Settings itself.
    return { back: { ...ROOT_CRUMB, icon: 'home' }, items: links(pathOf(top), SETTINGS_PAGES), current: id === undefined ? pathOf(top) : pathOf(top, id) }
  }
  if (top === 'dns' && id === 'sites') {
    return { back: { href: pathOf('dns'), label: 'DNS', icon: 'dns' }, items: [], current: pathOf(top, id) }
  }
  if (top === 'dns' && isDNSKind(id) && page !== undefined) {
    return { back: { href: pathOf('dns'), label: 'DNS', icon: 'dns' }, items: [], current: pathOf(top, id, page) }
  }
  if ((top === 'sites' || top === 'certificates') && id !== undefined) {
    const list = TABS.find((t) => t.id === top)!
    const back = { href: pathOf(top), label: list.label, icon: list.icon }
    if (id === 'new') return { back, items: [], current: pathOf(top, id) }
    const base = pathOf(top, id)
    // On the item's overview, no entry: the overview is the item itself,
    // reached by its crumb.
    return { back, items: links(base, pagesOf(top)), current: page === undefined ? base : `${base}/${page}` }
  }
  // The root's own level: the screens.
  return { items: SECTION_LINKS, current: canonical(top === undefined ? '/' : pathOf(top)) }
}

/**
 * Every level from the root down to this page, each but the last a link. It
 * starts at the root, drawn as a home mark.
 */
export function trailOf(pathname: string): NavLink[] {
  const [top, id, page] = segments(pathname)
  const out: NavLink[] = [ROOT_CRUMB]
  const tab = TABS.find((t) => t.id === tabOf(pathname))!
  if (tab.id === 'overview') return out
  const label = (list: readonly Section[], x: string | undefined) => list.find((s) => s.id === x)?.label ?? x ?? ''
  out.push({ href: canonical(pathOf(tab.id)), label: tab.label, icon: tab.icon, siblings: { kind: 'sections' } })
  if (top === 'settings' && id !== undefined) {
    out.push({ href: pathOf(top, id), label: label(SETTINGS_PAGES, id), icon: PAGE_ICONS[id], siblings: { kind: 'pages', links: links(pathOf(top), SETTINGS_PAGES) } })
    return out
  }
  if (top === 'dns' && id === 'sites') {
    out.push({ href: pathOf(top, id), label: 'Sites' })
    return out
  }
  if (top === 'dns' && isDNSKind(id) && page !== undefined) {
    const href = pathOf(top, id, page)
    // A record group is created at once, from its name: only a server has a page to fill in first.
    if (id === 'servers' && page === 'new') out.push({ href, label: 'New server' })
    else out.push({ href, label: page, siblings: { kind: id } })
    return out
  }
  if ((top === 'sites' || top === 'certificates') && id !== undefined) {
    const base = pathOf(top, id)
    if (id === 'new') {
      out.push({ href: base, label: 'New site' })
      return out
    }
    out.push({ href: base, label: id, siblings: { kind: top, page } })
    if (page !== undefined) {
      const pages = [{ href: base, label: 'Overview' }, ...links(base, pagesOf(top))]
      out.push({ href: `${base}/${page}`, label: label(pagesOf(top), page), icon: PAGE_ICONS[page], siblings: { kind: 'pages', links: pages } })
    }
    return out
  }
  return out
}

let reloadOnNavigate = false

/**
 * A new build is out: the next move within the app loads the page afresh,
 * which is the moment nothing typed can be lost.
 */
export function reloadOnNextNavigation() {
  reloadOnNavigate = true
}

/**
 * Go somewhere, query string and all, without reloading the app.
 *
 * pushState alone is invisible to everything watching the location: the
 * listeners are on popstate, which the browser fires only for Back and
 * Forward. Dispatching one says "the location changed" in the vocabulary every
 * screen is already listening in.
 */
export function navigate(url: string) {
  if (reloadOnNavigate) {
    window.location.assign(url)
    return
  }
  window.history.pushState(null, '', url)
  window.dispatchEvent(new PopStateEvent('popstate'))
}
