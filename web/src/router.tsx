import { useEffect, useState, type MouseEvent, type ReactNode } from 'react'
import { canonical, certHref, navigate, segments, siteHref } from './route'

/*
 * Client-side routing on real paths: /sites/<name>, never #/sites/<name>.
 * The server answers index.html for any path that is not a file of the
 * build, so a reload or a pasted link lands on the same page.
 */

export { certHref, navigate, siteHref }

/** Where the app is: its canonical path, split, and the query string. */
export type Location = { path: string; parts: string[]; query: URLSearchParams }

function read(): Location {
  const { pathname, search, hash } = window.location
  const path = canonical(pathname)
  // A path that names a branch or nothing known is completed in place, so the
  // address bar always shows the page on screen.
  if (path !== pathname) window.history.replaceState(null, '', path + search + hash)
  return { path, parts: segments(path), query: new URLSearchParams(search) }
}

/** The current location, kept up to date across navigate() and Back. */
export function useLocation(): Location {
  const [loc, setLoc] = useState(read)
  useEffect(() => {
    const onPop = () => setLoc(read())
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [])
  return loc
}

/**
 * A click handler that moves within the app instead of reloading it. A click
 * with a modifier, or another button, is left to the browser, so a link can
 * still be opened in a new tab.
 */
export function follow(to: string) {
  return (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    e.preventDefault()
    const here = window.location.pathname + window.location.search
    if (to !== here) navigate(to)
    window.scrollTo({ top: 0 })
  }
}

export function Link({
  to,
  className,
  children,
  title,
}: {
  to: string
  className?: string
  children: ReactNode
  title?: string
}) {
  return (
    <a href={to} onClick={follow(to)} className={className} title={title}>
      {children}
    </a>
  )
}
