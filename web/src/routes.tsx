import { type ReactNode } from 'react'
import { type Session } from './api'
import { Certificates } from './pages/certificates'
import { GroupPage } from './pages/dns/group'
import { DNSPage } from './pages/dns/index'
import { ServerPage } from './pages/dns/server'
import { SitesDNSPage } from './pages/dns/sites'
import { CertOverview } from './pages/item'
import { Logs } from './pages/logs/index'
import { Overview } from './pages/overview'
import { ConfigurationPage } from './pages/settings/configuration'
import { DiagnosticsPage } from './pages/settings/diagnostics'
import { DNSSettingsPage } from './pages/settings/dns'
import { GeneralPage } from './pages/settings/general'
import { SitePage } from './pages/sites/site'
import { Sites } from './pages/sites/list'

/*
 * Which page each path shows, in one table. A path is matched against it
 * after canonical() (route.ts) has completed it, so every path the app can
 * be on has its line; the first line that matches wins. A pattern's :name
 * segment matches any one segment, handed to render.
 *
 * fit: the page fits the window. It doesn't scroll itself; its list fills
 * what is left and scrolls within (kit's Scroll).
 */

type Route = {
  match: string
  render: (p: { name: string; session: Session }) => ReactNode
  fit?: boolean
}

const ROUTES: Route[] = [
  { match: '', render: () => <Overview />, fit: true },
  { match: 'sites', render: () => <Sites />, fit: true },
  { match: 'sites/new', render: () => <SitePage /> },
  { match: 'sites/:name/logs', render: ({ name }) => <Logs key={name} host={name} />, fit: true },
  { match: 'sites/:name', render: ({ name }) => <SitePage key={name} name={name} /> },
  { match: 'certificates', render: () => <Certificates />, fit: true },
  { match: 'certificates/:name', render: ({ name }) => <CertOverview key={name} name={name} /> },
  { match: 'dns', render: () => <DNSPage />, fit: true },
  { match: 'dns/sites', render: () => <SitesDNSPage />, fit: true },
  { match: 'dns/servers/:name', render: ({ name }) => <ServerPage key={name} name={name} /> },
  { match: 'dns/groups/:name', render: ({ name }) => <GroupPage key={name} name={name} />, fit: true },
  { match: 'logs', render: () => <Logs />, fit: true },
  { match: 'settings', render: ({ session }) => <GeneralPage session={session} /> },
  { match: 'settings/dns', render: () => <DNSSettingsPage /> },
  { match: 'settings/configuration', render: () => <ConfigurationPage />, fit: true },
  { match: 'settings/diagnostics', render: () => <DiagnosticsPage /> },
]

/** The route a canonical path's segments match, and the :name it matched; the overview's when none does. */
export function routeOf(parts: string[]): { route: Route; name: string } {
  for (const route of ROUTES) {
    const want = route.match === '' ? [] : route.match.split('/')
    if (want.length !== parts.length || !want.every((w, i) => w === ':name' || w === parts[i])) continue
    const at = want.indexOf(':name')
    return { route, name: at < 0 ? '' : parts[at]! }
  }
  return { route: ROUTES[0]!, name: '' }
}
