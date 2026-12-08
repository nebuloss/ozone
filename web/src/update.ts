/**
 * Whether this tab runs an older build than the server serves. Every
 * answer of the server names its build (X-Ozone-UI: the content-hashed
 * script of its index.html); the first that differs from the script running
 * here marks the tab stale, and the app takes the new build as soon as
 * nothing typed would be lost.
 */
import { useSyncExternalStore } from 'react'

const running = document.querySelector('script[type="module"][src]')?.getAttribute('src') ?? ''
const dev = running === '' || running.startsWith('/src/') // vite's dev server

let stale = false
const subscribers = new Set<() => void>()

/** Called with each answer's X-Ozone-UI. */
export function noteServedBuild(served: string | null) {
  if (dev || stale || !served || served === running) return
  stale = true
  for (const f of subscribers) f()
}

export function useStale() {
  return useSyncExternalStore(
    (f) => {
      subscribers.add(f)
      return () => subscribers.delete(f)
    },
    () => stale,
  )
}

// Forms that keep no saved copy of their own (data-tracked) count as
// unsaved once something is typed in them, until they leave the page.
const typedIn = new WeakSet<HTMLFormElement>()
document.addEventListener(
  'input',
  (e) => {
    const form = (e.target as Element | null)?.closest?.('form')
    if (form && !form.hasAttribute('data-tracked')) typedIn.add(form)
  },
  true,
)

/** Nothing typed and unsaved, no dialog open: a reload loses nothing. */
export function nothingToLose() {
  if (document.querySelector('[data-unsaved], [role="dialog"], [role="alertdialog"], [aria-modal="true"]')) return false
  for (const f of Array.from(document.forms)) if (typedIn.has(f)) return false
  return true
}
