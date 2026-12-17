import { useEffect, useState } from 'react'
import { api, type Cert, type HealthCheck, type Redirect } from '../../api'
import { Icon } from '../../icons'
import { Banner, Chip, EditRow, EditRows, IconButton, InlineInput, InlineSelect, TonalButton, fmtDay, useLoad } from '../../kit'

/* The site page's own fields: its redirects, its health checks, and its certificate. */

const codes: Record<number, string> = { 301: '301 permanent', 302: '302 temporary', 307: '307 temporary, same method', 308: '308 permanent, same method' }

/** Requests the site must keep answering: the list, then a bar to add one. */
export function HealthChecksField({ value, onChange }: { value: HealthCheck[]; onChange: (v: HealthCheck[]) => void }) {
  const [path, setPath] = useState('/')
  const [status, setStatus] = useState('')
  const [error, setError] = useState('')
  const add = () => {
    const p = path.trim()
    const st = status.trim()
    if (!p.startsWith('/') || /[\s#]/.test(p)) return setError('The path starts with / (a query is fine, no spaces).')
    const n = Number(st)
    if (st !== '' && !(Number.isInteger(n) && n >= 100 && n <= 599)) return setError('The status is an HTTP status, 100 to 599, or empty for any answer below 500.')
    if (value.some((k) => k.path === p)) return setError(`${p} is already checked.`)
    if (value.length >= 10) return setError('At most 10 health checks.')
    onChange([...value, st === '' ? { path: p } : { path: p, status: n }])
    setPath('/')
    setStatus('')
    setError('')
  }
  return (
    <div>
      {value.length === 0 ? (
        <p className="m-0 mb-2 text-sm text-on-surface-variant">No health check: changes are applied without one.</p>
      ) : (
        <EditRows className="mb-3">
          {value.map((k) => (
            <EditRow key={k.path}>
              <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 font-mono text-sm break-all text-on-surface">
                GET {k.path}
                <Icon name="forward" className="size-4 shrink-0 text-on-surface-variant" />
                <span className={k.status ? '' : 'font-sans text-on-surface-variant'}>{k.status ?? 'any answer below 500'}</span>
              </span>
              <IconButton icon="close" label={`Remove the health check of ${k.path}`} onClick={() => onChange(value.filter((x) => x.path !== k.path))} />
            </EditRow>
          ))}
        </EditRows>
      )}
      <div
        className="flex flex-wrap items-center gap-2"
        onKeyDown={(e) => {
          if (e.key === 'Enter' && (e.target as HTMLElement).tagName === 'INPUT') {
            e.preventDefault()
            add()
          }
        }}
      >
        <span className="font-mono text-sm text-on-surface-variant">GET</span>
        <InlineInput className="min-w-[10rem] flex-1" value={path} onChange={(e) => (setPath(e.target.value), setError(''))} placeholder="/health" aria-label="Path" />
        <Icon name="forward" className="size-5 text-on-surface-variant" />
        <InlineInput
          className="w-36"
          inputMode="numeric"
          value={status}
          onChange={(e) => (setStatus(e.target.value), setError(''))}
          placeholder="any below 500"
          aria-label="Status wanted"
        />
        <TonalButton icon="add" onClick={add} disabled={path.trim() === ''}>
          Add
        </TonalButton>
      </div>
      <span className={`block pt-1 text-xs ${error ? 'text-error' : 'text-on-surface-variant'}`}>
        {error || "Asked from the agent itself, by this site's name, without following redirects: a site's allow list must let the agent's own address in."}
      </span>
    </div>
  )
}

/** Exact paths sent elsewhere: the list, then a bar to add one. */
export function RedirectsField({ value, onChange }: { value: Redirect[]; onChange: (v: Redirect[]) => void }) {
  const [path, setPath] = useState('')
  const [to, setTo] = useState('')
  const [code, setCode] = useState(302)
  const [error, setError] = useState('')
  const add = () => {
    const p = path.trim()
    const t = to.trim()
    if (!p.startsWith('/') || /[\s?#*]/.test(p)) return setError('The path starts with / and is exact: no query, no wildcard.')
    if (!(t.startsWith('/') || /^https?:\/\/\S+$/.test(t))) return setError('Send it to a path starting with / or to an http(s) URL.')
    if (value.some((r) => r.path === p)) return setError(`${p} is already redirected.`)
    onChange([...value, { path: p, to: t, code }])
    setPath('')
    setTo('')
    setError('')
  }
  return (
    <div>
      {value.length === 0 ? (
        <p className="m-0 mb-2 text-sm text-on-surface-variant">No redirect.</p>
      ) : (
        <EditRows className="mb-3">
          {value.map((r) => (
            <EditRow key={r.path}>
              <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 font-mono text-sm break-all text-on-surface">
                {r.path}
                <Icon name="forward" className="size-4 shrink-0 text-on-surface-variant" />
                {r.to}
                <span className="font-sans text-xs text-on-surface-variant">{codes[r.code ?? 302] ?? r.code}</span>
              </span>
              <IconButton icon="close" label={`Remove the redirect of ${r.path}`} onClick={() => onChange(value.filter((x) => x.path !== r.path))} />
            </EditRow>
          ))}
        </EditRows>
      )}
      <div
        className="flex flex-wrap items-center gap-2"
        onKeyDown={(e) => {
          if (e.key === 'Enter' && (e.target as HTMLElement).tagName === 'INPUT') {
            e.preventDefault()
            add()
          }
        }}
      >
        <InlineInput className="w-32 min-w-0" value={path} onChange={(e) => (setPath(e.target.value), setError(''))} placeholder="/path" aria-label="Path" />
        <Icon name="forward" className="size-5 text-on-surface-variant" />
        <InlineInput
          className="min-w-[12rem] flex-1"
          value={to}
          onChange={(e) => (setTo(e.target.value), setError(''))}
          placeholder="/other or https://…"
          aria-label="To"
        />
        <InlineSelect value={code} onChange={(e) => setCode(Number(e.target.value))} aria-label="Kind">
          {[302, 301, 307, 308].map((c) => (
            <option key={c} value={c}>
              {codes[c]}
            </option>
          ))}
        </InlineSelect>
        <TonalButton icon="add" onClick={add} disabled={path.trim() === '' || to.trim() === ''}>
          Add
        </TonalButton>
      </div>
      <span className={`block pt-1 text-xs ${error ? 'text-error' : 'text-on-surface-variant'}`}>
        {error || 'Checked before the upstream is asked: e.g. / to /mcp.'}
      </span>
    </div>
  )
}

/** The certificate picker: NPM's drop-down, as cards that say what each
 * certificate covers, until when, and whether it fits the name typed. */
export function CertPicker({
  name,
  value,
  onChange,
  disabled,
}: {
  name: string
  value: string
  onChange: (v: string) => void
  disabled?: boolean
}) {
  const [debounced, setDebounced] = useState(name)
  useEffect(() => {
    const t = window.setTimeout(() => setDebounced(name.trim().toLowerCase()), 250)
    return () => window.clearTimeout(t)
  }, [name])
  const { data, error } = useLoad<Cert[]>('certificates-for', () => api.certificates(debounced.includes('.') ? debounced : undefined), [debounced])

  const option = (key: string, checked: boolean, body: JSX.Element, unusable = false) => (
    <label
      key={key}
      className={`flex cursor-pointer items-start gap-3 rounded-[var(--radius-md3-m)] border px-4 py-3.5 ${
        checked ? 'border-primary bg-primary/8 shadow-[inset_0_0_0_1px_var(--color-primary)]' : 'border-outline-variant bg-surface hover:bg-on-surface/4'
      } ${unusable ? 'opacity-60' : ''} ${disabled ? 'pointer-events-none' : ''} has-[:focus-visible]:outline-3 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-primary`}
    >
      <input type="radio" name="certificate" checked={checked} disabled={disabled} onChange={() => onChange(key)} className="mt-0.5 size-5 accent-primary" />
      <span className="min-w-0 flex-1">{body}</span>
    </label>
  )

  return (
    <fieldset className="m-0 min-w-0 border-0 p-0">
      <legend className="mb-1 p-0 text-base font-medium">HTTPS</legend>
      <p className="mt-0 mb-3 text-on-surface-variant">Pick a certificate to serve the site over HTTPS; plain HTTP then redirects to it.</p>
      {error && <Banner tone="error" className="mb-3">{error}</Banner>}
      <div className="grid gap-2">
        {option(
          '',
          value === '',
          <>
            <span className="flex items-center gap-2 font-medium">
              <Icon name="lockOpen" className="size-[18px] text-on-surface-variant" /> None
            </span>
            <span className="block text-on-surface-variant">Plain HTTP only.</span>
          </>,
        )}
        {(data ?? []).map((c) =>
          option(
            c.name,
            value === c.name,
            <>
              <span className="flex items-center gap-2 font-medium">
                <Icon name="cert" className="size-[18px] text-primary" /> {c.name}
              </span>
              {c.error ? (
                <span className="block text-error">Unreadable: {c.error}</span>
              ) : (
                <>
                  <span className="block break-words text-on-surface-variant">{c.names.join(', ')}</span>
                  <span className="mt-2 flex flex-wrap gap-1.5">
                    {c.expired ? <Chip tone="bad">expired {fmtDay(c.not_after)}</Chip> : <Chip tone={c.soon ? 'warn' : 'plain'}>until {fmtDay(c.not_after)}</Chip>}
                    {c.covers === true && <Chip tone="ok" icon="ok">covers this name</Chip>}
                    {c.covers === false && <Chip tone="bad">doesn't cover this name</Chip>}
                  </span>
                </>
              )}
            </>,
            Boolean(c.error || c.expired),
          ),
        )}
      </div>
      <p className="mt-2 mb-0 text-xs text-on-surface-variant">
        A certificate is a pair of files written by Certimate, named in config.yaml on the agent.
      </p>
    </fieldset>
  )
}
