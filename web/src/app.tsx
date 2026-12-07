import { useCallback, useEffect, useState } from 'react'
import { liveStream } from './live'
import { api, setCSRF, setUnauthorizedHandler, type Session } from './api'
import { Mark } from './icons'
import { Spinner, TextButton, forgetReads, useLive } from './kit'
import { Breadcrumbs, NavRail } from './nav'
import { NoticeBell } from './notices'
import { ConfigurationPage, GeneralPage } from './pages/config'
import { Logs } from './pages/logs'
import { Certificates } from './pages/certificates'
import { DNSPage, DNSSettingsPage, GroupPage, ServerPage, SitesDNSPage } from './pages/dns'
import { Login } from './pages/login'
import { CertOverview } from './pages/item'
import { Overview } from './pages/overview'
import { DiagnosticsPage } from './pages/diagnostics'
import { SitePage, Sites } from './pages/sites'
import { navLevel, reloadOnNextNavigation, tabOf, trailOf } from './route'
import { useLocation } from './router'
import ThemeToggle from './theme-toggle'

type State = { phase: 'probing' } | { phase: 'out' } | { phase: 'in'; session: Session }

/** One width for the header, the trail, the rail and the page. */
const MEASURE = 'max-w-[110rem]'

export default function App() {
  const [state, setState] = useState<State>({ phase: 'probing' })

  const signedIn = useCallback((session: Session) => {
    setCSRF(session.csrf)
    setState({ phase: 'in', session })
  }, [])

  useEffect(() => {
    setUnauthorizedHandler(() => {
      // The session is gone (signed out elsewhere, or the UI restarted and
      // forgot it): the login screen, in place, with the page kept.
      liveStream.reset()
      forgetReads()
      setState({ phase: 'out' })
    })
    api.session().then(signedIn, () => setState({ phase: 'out' }))
  }, [signedIn])

  if (state.phase === 'probing') {
    return (
      <div className="grid min-h-dvh place-items-center">
        <Spinner />
      </div>
    )
  }
  if (state.phase === 'out') return <Login onLogin={signedIn} />
  return <Shell session={state.session} onSignedOut={() => setState({ phase: 'out' })} />
}

/**
 * Whether the server now serves another build than the one running here: the
 * script index.html names is content-hashed, so a deploy changes it. Asked
 * whenever the live stream comes back (a restart drops it) and when the tab
 * is shown again.
 */
function useUpdateAvailable() {
  const live = useLive()
  const [stale, setStale] = useState(false)
  useEffect(() => {
    const running = document.querySelector('script[type="module"][src]')?.getAttribute('src') ?? ''
    if (running === '' || running.startsWith('/src/')) return // vite dev server
    const check = async () => {
      if (document.visibilityState !== 'visible') return
      try {
        const res = await fetch('/', { cache: 'no-cache', credentials: 'same-origin' })
        const served = /<script[^>]*type="module"[^>]*src="([^"]+)"/.exec(await res.text())?.[1] ?? ''
        if (served !== '' && served !== running) setStale(true)
      } catch {
        // Unreachable now: the next reconnection asks again.
      }
    }
    if (live) void check()
    document.addEventListener('visibilitychange', check)
    return () => document.removeEventListener('visibilitychange', check)
  }, [live])
  return stale
}

/**
 * Take a new build without asking, at the first moment it loses nothing: at
 * once when no form or dialog is open, else on the next move within the app,
 * or when the tab is hidden with nothing open.
 */
function useTakeUpdates() {
  const updated = useUpdateAvailable()
  useEffect(() => {
    if (!updated) return
    reloadOnNextNavigation()
    const safe = () => document.querySelector('form, [role="dialog"], [role="alertdialog"], [aria-modal="true"]') === null
    if (safe()) {
      window.location.reload()
      return
    }
    const onHide = () => {
      if (document.visibilityState === 'hidden' && safe()) window.location.reload()
    }
    document.addEventListener('visibilitychange', onHide)
    return () => document.removeEventListener('visibilitychange', onHide)
  }, [updated])
}

function LiveDot() {
  const live = useLive()
  return (
    <span
      title={live ? 'Every page keeps itself up to date.' : 'Not connected: pages read again every 30 seconds.'}
      aria-live="polite"
      className="flex items-center gap-1.5 self-center text-xs whitespace-nowrap text-on-surface-variant"
    >
      <span className={`size-1.5 shrink-0 rounded-full ${live ? 'bg-primary' : 'bg-error'}`} aria-hidden />
      {live ? 'live' : 'offline'}
    </span>
  )
}

function Shell({ session, onSignedOut }: { session: Session; onSignedOut: () => void }) {
  const { path, parts } = useLocation()
  useTakeUpdates()
  const tab = tabOf(path)
  const [, item = '', page = ''] = parts
  // Every screen reads afresh when it mounts, so a change needs no relay.
  const changed = useCallback(() => {}, [])

  // The tab's title: the page, short enough to read in a tab. A site's
  // name is cut to its first label, the section is left out under an item,
  // and the agent ends it so tabs on several agents tell apart.
  useEffect(() => {
    const crumbs = trailOf(path).slice(1).map((c) => c.label.split('.')[0]!)
    const page = crumbs.length > 2 ? crumbs.slice(-2).reverse().join(' · ') : (crumbs.at(-1) ?? 'Overview')
    document.title = `${page} · ${session.agent?.name ?? 'ozone'}`
  }, [path, session.agent])

  const signOut = async () => {
    try {
      await api.logout()
    } catch {
      // Leaving locally matters more than the round trip succeeding.
    }
    liveStream.reset()
    forgetReads()
    onSignedOut()
  }

  return (
    <div className="min-h-dvh">
      <header className="sticky top-0 z-30 bg-surface/85 backdrop-blur-md">
        <div className={`mx-auto flex ${MEASURE} items-center justify-between gap-4 px-4 pt-4 sm:px-6`}>
          <div className="flex min-w-0 items-center gap-3">
            <Mark className="size-10 shrink-0" />
            <h1 className="m-0 flex min-w-0 items-baseline gap-2 text-lg leading-10 font-normal whitespace-nowrap text-on-surface">
              ozone
              <span className="truncate font-mono text-xs text-on-surface-variant">{session.version}</span>
              <LiveDot />
            </h1>
          </div>
          <div className="flex min-w-0 flex-wrap items-center justify-end gap-2 whitespace-nowrap">
            <a
              href="https://github.com/nebuloss/ozone"
              target="_blank"
              rel="noopener noreferrer"
              aria-label="Source on GitHub"
              title="Source on GitHub"
              className="state-layer grid size-10 shrink-0 place-items-center rounded-[var(--radius-md3-full)] border border-outline text-on-surface-variant"
            >
              <svg viewBox="0 0 24 24" className="size-5 fill-current" aria-hidden>
                <path d="M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12" />
              </svg>
            </a>
            <NoticeBell />
            <ThemeToggle />
            <TextButton icon="logout" onClick={() => void signOut()}>
              Sign out
            </TextButton>
          </div>
        </div>
        <div className={`mx-auto ${MEASURE} px-4 py-3 sm:px-6`}>
          <Breadcrumbs trail={trailOf(path)} />
        </div>
      </header>

      <div className={`mx-auto w-full ${MEASURE} px-4 sm:px-6 md:flex md:items-start md:gap-8 md:pt-6`}>
        <aside className="hidden w-56 shrink-0 md:sticky md:top-32 md:block">
          <NavRail level={navLevel(path)} />
        </aside>
        <div className="pt-4 md:hidden">
          <NavRail level={navLevel(path)} row />
        </div>
        <main key={path} className="min-w-0 flex-1 pt-6 pb-16 md:pt-0">
          {tab === 'overview' && <Overview onChange={changed} />}
          {tab === 'sites' &&
            (item === '' ? (
              <Sites filter="all" onChange={changed} />
            ) : item === 'new' ? (
              <SitePage onChange={changed} />
            ) : page === 'logs' ? (
              <Logs key={item} host={item} />
            ) : (
              <SitePage key={item} name={item} onChange={changed} />
            ))}
          {tab === 'certificates' && (item === '' ? <Certificates /> : <CertOverview key={item} name={item} />)}
          {tab === 'dns' &&
            (item === 'servers' && page !== '' ? (
              <ServerPage key={page} name={page} />
            ) : item === 'sites' ? (
              <SitesDNSPage />
            ) : item === 'groups' && page !== '' ? (
              <GroupPage key={page} name={page} />
            ) : (
              <DNSPage />
            ))}
          {tab === 'logs' && <Logs />}
          {tab === 'settings' &&
            (item === 'dns' ? (
              <DNSSettingsPage />
            ) : item === 'configuration' ? (
              <ConfigurationPage />
            ) : item === 'diagnostics' ? (
              <DiagnosticsPage />
            ) : (
              <GeneralPage session={session} />
            ))}
        </main>
      </div>
    </div>
  )
}
