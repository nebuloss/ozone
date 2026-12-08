import { useCallback, useEffect, useState } from 'react'
import { liveStream } from './live'
import { api, setCSRF, setUnauthorizedHandler, type Session } from './api'
import { GitHubLink, Mark } from './icons'
import { Spinner, TextButton, forgetReads, useLive, useLiveSwitch } from './kit'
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
import { noteServedBuild, nothingToLose, useStale } from './update'
import { useLocation } from './router'
import ThemeToggle from './theme-toggle'

type State = { phase: 'probing' } | { phase: 'out' } | { phase: 'in'; session: Session }

/** One width for the header, the trail, the rail and the page. */
const MEASURE = 'max-w-[110rem]'

export default function App() {
  const [state, setState] = useState<State>({ phase: 'probing' })
  const stale = useTakeUpdates()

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
  return (
    <>
      {state.phase === 'out' ? <Login onLogin={signedIn} /> : <Shell session={state.session} onSignedOut={() => setState({ phase: 'out' })} />}
      {stale && <UpdateBanner />}
    </>
  )
}

/**
 * Take a new build without asking, at the first moment it loses nothing: at
 * once when nothing is typed and unsaved and no dialog is open, else as soon
 * as that is true (checked every two seconds), on the next move within the
 * app, or from the banner. Showing the tab again asks the server afresh.
 */
function useTakeUpdates() {
  const stale = useStale()
  useEffect(() => {
    const ask = () => {
      if (document.visibilityState === 'visible')
        fetch('/', { method: 'HEAD', cache: 'no-store', credentials: 'same-origin' }).then(
          (res) => noteServedBuild(res.headers.get('X-Ozone-UI')),
          () => {},
        )
    }
    document.addEventListener('visibilitychange', ask)
    return () => document.removeEventListener('visibilitychange', ask)
  }, [])
  useEffect(() => {
    if (!stale) return
    reloadOnNextNavigation()
    const tryNow = () => nothingToLose() && window.location.reload()
    tryNow()
    const t = window.setInterval(tryNow, 2000)
    return () => window.clearInterval(t)
  }, [stale])
  return stale
}

/** Said while a new build waits for unsaved changes. */
function UpdateBanner() {
  return (
    <div role="status" className="fixed inset-x-0 bottom-4 z-50 flex justify-center px-4">
      <div className="flex items-center gap-3 rounded-[var(--radius-md3-full)] bg-inverse-surface py-1.5 pr-1.5 pl-5 text-sm text-inverse-on-surface shadow-lg">
        ozone was updated: it reloads once your changes are saved.
        <TextButton onClick={() => window.location.reload()}>Reload now</TextButton>
      </div>
    </div>
  )
}

/**
 * The Live switch, after claudication's: on, every page keeps itself up to
 * date (the log at most every 10 s); off, nothing reads by itself, for a tab
 * left open on a spare screen. Remembered, and the same in every tab.
 */
function LiveToggle() {
  const [on, setOn] = useLiveSwitch()
  const connected = useLive()
  const title = !on
    ? 'Pages update only when opened. Click to keep them up to date.'
    : connected
      ? 'Pages keep themselves up to date. Click to stop.'
      : 'Not connected to the agent: pages read again every 30 seconds. Click to stop.'
  return (
    <button
      type="button"
      onClick={() => setOn(!on)}
      aria-pressed={on}
      title={title}
      className={`state-layer inline-flex h-10 items-center gap-2 rounded-[var(--radius-md3-full)] border border-outline px-3 text-sm font-medium ${
        on ? 'text-primary' : 'text-on-surface-variant'
      }`}
    >
      <span className={`size-1.5 shrink-0 rounded-full ${!on ? 'bg-on-surface-variant/50' : connected ? 'bg-primary' : 'bg-error'}`} aria-hidden />
      Live
    </button>
  )
}

function Shell({ session, onSignedOut }: { session: Session; onSignedOut: () => void }) {
  const { path, parts } = useLocation()
  const tab = tabOf(path)
  const [, item = '', page = ''] = parts
  // Every screen reads afresh when it mounts, so a change needs no relay.
  const changed = useCallback(() => {}, [])

  useEffect(() => {
    document.title = `ozone / ${session.agent?.name ?? 'agent'}`
  }, [session.agent])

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
            </h1>
          </div>
          <div className="flex min-w-0 flex-wrap items-center justify-end gap-2 whitespace-nowrap">
            <LiveToggle />
            <GitHubLink />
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
