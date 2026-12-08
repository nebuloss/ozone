import { useEffect, useState, type FormEvent } from 'react'
import { api, ApiError, type AgentRef, type Session, type SignedOut } from '../api'
import { GitHubLink, Icon, Mark } from '../icons'
import { Banner, Field, FilledButton } from '../kit'
import ThemeToggle from '../theme-toggle'

export function Login({ onLogin }: { onLogin: (s: Session) => void }) {
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [agent, setAgent] = useState<AgentRef | null>(null)
  const [version, setVersion] = useState('')
  // No account yet: it is set on the agent, never from a browser.
  const [noAccount, setNoAccount] = useState(false)

  // The login page names the agent, so a wrong tab is caught before typing
  // a password into it.
  useEffect(() => {
    api.session().catch((e: unknown) => {
      if (e instanceof ApiError && typeof e.body === 'object' && e.body !== null && 'agent' in e.body) {
        const out = e.body as SignedOut
        setAgent(out.agent)
        setVersion(out.version ?? '')
        setNoAccount(out.needs_setup === true)
      }
    })
  }, [])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      onLogin(await api.login(password))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setPassword('')
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="flex min-h-dvh flex-col bg-[radial-gradient(1200px_600px_at_10%_-10%,color-mix(in_srgb,var(--color-primary)_18%,transparent),transparent_60%),radial-gradient(900px_500px_at_110%_110%,color-mix(in_srgb,var(--color-tertiary)_14%,transparent),transparent_60%)] px-4 pt-4 pb-6">
      <header className="mx-auto flex w-full max-w-[110rem] items-center justify-between gap-4 sm:px-2">
        <span className="text-sm text-on-surface-variant">
          ozone{version && <span className="ml-2 font-mono text-xs">{version}</span>}
        </span>
        <div className="flex items-center gap-2">
          <GitHubLink />
          <ThemeToggle />
        </div>
      </header>
      <div className="flex flex-1 items-center justify-center py-6">
      <form onSubmit={submit} className="w-full max-w-[400px] rounded-[var(--radius-md3-xl)] bg-surface-low px-7 pt-8 pb-7 shadow-md">
        <div className="mb-6 flex flex-col items-center gap-2 text-center">
          <Mark className="size-14" />
          <div className="text-[28px] leading-9 font-medium">ozone</div>
          {agent && (
            <span className="inline-flex h-8 items-center gap-1.5 rounded-[var(--radius-md3-s)] bg-secondary-container px-3 font-medium text-on-secondary-container">
              <Icon name="dns" className="size-[18px]" />
              {agent.name}
            </span>
          )}
        </div>
        {error && (
          <Banner tone="error" className="mb-5">
            {error}
          </Banner>
        )}
        {noAccount && (
          <Banner tone="warn" className="mb-5">
            No account yet. Set one on the agent: <code className="font-mono">ozone passwd</code>
          </Banner>
        )}
        <Field label="Password" type="password" value={password} onChange={setPassword} autoComplete="current-password" required name="password" autoFocus />
        <FilledButton type="submit" disabled={busy || noAccount} className="w-full">
          {busy ? 'Checking…' : 'Log in'}
        </FilledButton>
      </form>
      </div>
    </main>
  )
}
