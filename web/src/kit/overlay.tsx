import { createContext, useCallback, useContext, useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { DangerButton, FilledButton, TextButton } from './buttons'
import { errText } from './data'
import { Banner } from './display'

/* What opens over a page: dialogs and snackbars, and running an action that may fail. */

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

/**
 * A dialog that is a form: its fields, the error of the last try above
 * them, Cancel and the submit button. Enter in a field submits, as the
 * button does; the button is the form's though it sits in the dialog's
 * actions, outside the <form>.
 */
export function FormDialog({
  title,
  description,
  onClose,
  onSubmit,
  error,
  submit,
  disabled,
  children,
}: {
  title: string
  /** A line above the fields. */
  description?: ReactNode
  onClose: () => void
  onSubmit: () => void
  error: string
  /** The submit button's label. */
  submit: string
  disabled?: boolean
  children: ReactNode
}) {
  const id = useId()
  return (
    <Dialog
      title={title}
      onClose={onClose}
      actions={
        <>
          <TextButton onClick={onClose}>Cancel</TextButton>
          <FilledButton type="submit" form={id} disabled={disabled}>
            {submit}
          </FilledButton>
        </>
      }
    >
      <form
        id={id}
        onSubmit={(e) => {
          e.preventDefault()
          onSubmit()
        }}
      >
        {description && <p className="mt-0 mb-4 text-sm">{description}</p>}
        {error && (
          <Banner tone="error" className="mb-4">
            {error}
          </Banner>
        )}
        {children}
      </form>
    </Dialog>
  )
}

type Ask = {
  title: string
  body: ReactNode
  action: string
  run: () => Promise<void>
}

/**
 * confirm-and-run: a dialog whose action may fail and say why. ask() opens
 * any; remove() the usual one, "Remove this <what>?", with a line of what
 * removing it does.
 */
export function useConfirm() {
  const [state, setState] = useState<null | Ask>(null)
  const { run, busy, error, setError } = useAction()
  const close = useCallback(() => {
    setState(null)
    setError('')
  }, [setError])
  const node = state && (
    <Dialog
      title={state.title}
      tone="danger"
      onClose={close}
      actions={
        <>
          <TextButton onClick={close}>Cancel</TextButton>
          <DangerButton icon="delete" disabled={busy} onClick={() => void run(state.run).then((ok) => ok && close())}>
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
  const remove = ({ what, body, run }: { what: string; body: ReactNode; run: () => Promise<void> }) =>
    setState({ title: `Remove this ${what}?`, body: <p className="m-0">{body}</p>, action: 'Remove', run })
  return { ask: setState, remove, node }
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

/**
 * An action that may fail (a save, a removal): busy while it runs, and why
 * it failed, kept in error for the page to show. run() resolves to whether
 * it succeeded. With snackError, the failure is said in a snackbar instead;
 * with scrollUp, the page goes back to its top, where it shows the error.
 */
export function useAction() {
  const snack = useSnack()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = useCallback(
    async (f: () => Promise<unknown>, opts: { snackError?: boolean; scrollUp?: boolean } = {}) => {
      setBusy(true)
      setError('')
      try {
        await f()
        return true
      } catch (e) {
        if (opts.snackError) snack(errText(e), 'error')
        else setError(errText(e))
        if (opts.scrollUp) window.scrollTo({ top: 0, behavior: 'smooth' })
        return false
      } finally {
        setBusy(false)
      }
    },
    [snack],
  )
  return { run, busy, error, setError }
}
