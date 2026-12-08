import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, type Cert, type Group, type Redirect, type Site, type SiteInput } from '../api'
import { Icon, type IconName } from '../icons'
import {
  Banner,
  Card,
  CardTitle,
  Scroll,
  ListField,
  Chip,
  Empty,
  Field,
  FilledButton,
  IconButton,
  PageHeader,
  Spinner,
  Switch,
  TextButton,
  fmtDay,
  useConfirm,
  useLoad,
  useSnack,
  List,
  ListRow,
  SearchField,
  TonalButton,
} from '../kit'
import { READS } from '../live'
import { Link, certHref, navigate, siteHref } from '../router'

export function CertChip({ site }: { site: Site }) {
  if (!site.https) return <Chip icon="lockOpen">HTTP only</Chip>
  const c = site.cert
  if (!c) return <Chip tone="bad" icon="fail">certificate {site.certificate} missing</Chip>
  if (c.error) return <Chip tone="bad" icon="fail">{c.name}: unreadable</Chip>
  if (c.expired) return <Chip tone="bad" icon="cert">{c.name} · expired {fmtDay(c.not_after)}</Chip>
  if (c.soon) return <Chip tone="warn" icon="cert">{c.name} · until {fmtDay(c.not_after)}</Chip>
  return (
    <Chip tone="ok" icon="lock">
      HTTPS · {c.name} · until {fmtDay(c.not_after)}
    </Chip>
  )
}

export function shortName(name: string) {
  return name.split('.')[0]
}

export function Sites({ filter, onChange }: { filter: 'all' | 'https' | 'http'; onChange: () => void }) {
  const { data, error, loading, reload } = useLoad(() => api.sites(), [], READS.sites)
  const [q, setQ] = useState('')
  const snack = useSnack()
  const confirm = useConfirm()
  const rows = useMemo(() => {
    const all = data?.sites ?? []
    return all.filter(
      (s) =>
        (filter === 'all' || (filter === 'https') === s.https) &&
        (q === '' || s.name.includes(q.toLowerCase()) || s.upstream.includes(q)),
    )
  }, [data, filter, q])

  const remove = (s: Site) =>
    confirm.ask({
      title: 'Remove this site?',
      body: (
        <p className="m-0">
          <strong className="text-on-surface">{s.name}</strong> stops being served, and its DNS name stops resolving, at once.
        </p>
      ),
      action: 'Remove',
      run: async () => {
        await api.deleteSite(s.name)
        snack(`Removed and applied: ${s.name}.`)
        reload()
        onChange()
      },
    })

  return (
    <>
      <PageHeader
        title="All sites"
        subtitle="Each site is a name, with its DNS record, forwarded to an upstream."
        actions={
          <FilledButton icon="add" to="/sites/new">
            Add a site
          </FilledButton>
        }
      />
      {error && <Banner tone="error" className="mb-6">{error}</Banner>}
      {loading && !data && <Spinner />}
      {data && (
        <>
          <div className="mb-4 flex flex-wrap items-center gap-3">
            <SearchField value={q} onChange={setQ} placeholder="Search names and upstreams" />
          </div>
          {rows.length === 0 ? (
            <Empty action={data.sites.length === 0 ? <FilledButton icon="add" to="/sites/new">Add a site</FilledButton> : undefined}>
              {data.sites.length === 0 ? 'No sites yet. A site is a name, an upstream, and a certificate for HTTPS.' : 'No site matches.'}
            </Empty>
          ) : (
            <Scroll>
            <List>
              {rows.map((s) => (
                <ListRow
                  key={s.name}
                  icon={s.problem ? 'warn' : s.https ? 'lock' : 'lockOpen'}
                  tone={s.problem ? 'bad' : s.https ? 'primary' : 'plain'}
                  title={s.name}
                  to={siteHref(s.name)}
                  sub={
                    <>
                      <Icon name="forward" className="size-4" />
                      <span className="font-mono text-[13px] break-all">{s.upstream}</span>
                      {s.websocket_upstream && <span className="font-mono text-[13px]">· ws {s.websocket_upstream}</span>}
                    </>
                  }
                  chips={
                    <>
                      <CertChip site={s} />
                      {s.problem && <Chip tone="bad">{s.problem}</Chip>}
                      {(s.aliases ?? []).length > 0 && (
                        <Chip title={s.aliases.map((a) => `${aliasURL(a, s.https)} → ${s.name}`).join('\n')}>
                          alias{s.aliases.length === 1 ? '' : 'es'} {s.aliases.join(', ')}
                        </Chip>
                      )}
                      {s.tls_insecure_upstream && <Chip tone="warn">upstream certificate not verified</Chip>}
                      {s.block_exploits && <Chip>blocks exploits</Chip>}
                      {s.max_body_mb > 0 && <Chip>uploads ≤ {s.max_body_mb} MiB</Chip>}
                      {(s.redirects ?? []).length > 0 && (
                        <Chip title={s.redirects.map((r) => `${r.path} → ${r.to}`).join('\n')}>
                          {s.redirects.length} redirect{s.redirects.length === 1 ? '' : 's'}
                        </Chip>
                      )}
                    </>
                  }
                  actions={
                    <>
                      <IconButton icon="open" label={`Open ${s.name} in a new tab`} href={`${s.https ? 'https' : 'http'}://${s.name}/`} />
                      <IconButton icon="delete" label={`Remove ${s.name}`} tone="error" onClick={() => remove(s)} />
                    </>
                  }
                />
              ))}
            </List>
            </Scroll>
          )}
        </>
      )}
      {confirm.node}
    </>
  )
}

const blank: SiteInput = {
  name: '',
  upstream: '',
  certificate: '',
  websocket_upstream: '',
  tls_insecure_upstream: false,
  aliases: [],
  block_exploits: false,
  max_body_mb: 0,
  redirects: [],
  websocket_fallback: false,
}

/** The URL an alias answers: a single label over plain HTTP only. */
function aliasURL(alias: string, https: boolean) {
  return `${https && alias.includes('.') ? 'https' : 'http'}://${alias}/`
}

/** Why an alias can't be added, or ''. */
function aliasProblem(a: string, site: string, zones: string[]) {
  a = a.toLowerCase()
  if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/.test(a)) return `${a} is not a host name.`
  if (a === site.trim().toLowerCase()) return `${a} is the site's own name.`
  if (a.includes('.') && zones.length && !zones.some((z) => a === z || a.endsWith('.' + z)))
    return `${a} is not under ${zones.join(' or ')}: use a single word or a name under it.`
  return ''
}

const rowLook =
  'flex items-center gap-3 rounded-[var(--radius-md3-xs)] bg-surface-lowest py-1 pr-1 pl-4 first:rounded-t-[var(--radius-md3-m)] last:rounded-b-[var(--radius-md3-m)]'
const inputLook =
  'h-10 min-w-0 rounded-[var(--radius-md3-xs)] border border-outline-variant bg-surface-highest px-3 font-mono text-sm text-on-surface outline-none placeholder:font-sans placeholder:text-on-surface-variant focus:border-2 focus:border-primary focus:px-[11px]'
const codes: Record<number, string> = { 301: '301 permanent', 302: '302 temporary', 307: '307 temporary, same method', 308: '308 permanent, same method' }

/** Exact paths sent elsewhere: the list, then a bar to add one. */
function RedirectsField({ value, onChange }: { value: Redirect[]; onChange: (v: Redirect[]) => void }) {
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
        <ul className="m-0 mb-3 flex list-none flex-col gap-0.5 p-0">
          {value.map((r) => (
            <li key={r.path} className={rowLook}>
              <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 font-mono text-sm break-all text-on-surface">
                {r.path}
                <Icon name="forward" className="size-4 shrink-0 text-on-surface-variant" />
                {r.to}
                <span className="font-sans text-xs text-on-surface-variant">{codes[r.code ?? 302] ?? r.code}</span>
              </span>
              <IconButton icon="close" label={`Remove the redirect of ${r.path}`} onClick={() => onChange(value.filter((x) => x.path !== r.path))} />
            </li>
          ))}
        </ul>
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
        <input className={`${inputLook} w-32`} value={path} onChange={(e) => (setPath(e.target.value), setError(''))} placeholder="/path" aria-label="Path" spellCheck={false} />
        <Icon name="forward" className="size-5 text-on-surface-variant" />
        <input
          className={`${inputLook} min-w-[12rem] flex-1`}
          value={to}
          onChange={(e) => (setTo(e.target.value), setError(''))}
          placeholder="/other or https://…"
          aria-label="To"
          spellCheck={false}
        />
        <select
          className="h-10 cursor-pointer rounded-[var(--radius-md3-xs)] border border-outline-variant bg-surface-highest px-2 text-sm text-on-surface"
          value={code}
          onChange={(e) => setCode(Number(e.target.value))}
          aria-label="Kind"
        >
          {[302, 301, 307, 308].map((c) => (
            <option key={c} value={c}>
              {codes[c]}
            </option>
          ))}
        </select>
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
function CertPicker({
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
  const { data, error } = useLoad<Cert[]>(() => api.certificates(debounced.includes('.') ? debounced : undefined), [debounced])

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

/** What a check is about, by how its line starts. */
function aspectOf(detail: string): { label: string; icon: IconName; value: string } {
  const d = detail.trim()
  if (/^DNS\b/.test(d)) return { label: 'DNS', icon: 'dns', value: d.replace(/^DNS:?\s*/, '') }
  if (/^(certificate|plain HTTP)/.test(d)) return { label: 'Certificate', icon: 'cert', value: d.replace(/^certificate:?\s*/, '') }
  if (/^upstream\b/.test(d)) return { label: 'Upstream', icon: 'forward', value: d.replace(/^upstream\s*/, '') }
  return { label: 'Check', icon: 'info', value: d }
}

/**
 * The site's status, a tile each: its DNS answer, its certificate and its
 * upstream(s), from the agent's last check, each green or red with what was
 * found.
 */
function SiteStatus({ site, group, checkedAt }: { site: Site; group?: Group; checkedAt?: string }) {
  const failing = group?.checks.filter((c) => c.state === 'fail').length ?? 0
  const look = {
    ok: { box: 'bg-surface-lowest', mark: 'bg-success-container text-on-success-container', icon: 'ok' as IconName },
    fail: { box: 'bg-error-container/60 shadow-[inset_0_0_0_1px_var(--color-error)]', mark: 'bg-error text-on-error', icon: 'fail' as IconName },
    info: { box: 'bg-surface-lowest', mark: 'bg-surface-highest text-on-surface-variant', icon: 'info' as IconName },
  }
  return (
    <Card className="mb-4">
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <span
          className={`grid size-10 place-items-center rounded-full ${
            !group ? 'bg-surface-highest text-on-surface-variant' : failing > 0 ? 'bg-error text-on-error' : 'bg-success-container text-on-success-container'
          }`}
        >
          <Icon name={!group ? 'info' : failing > 0 ? 'fail' : 'ok'} className="size-6" />
        </span>
        <span className="min-w-0 flex-1">
          <span className="block text-base font-medium text-on-surface">
            {!group ? 'Not checked yet' : failing > 0 ? `${failing} problem${failing === 1 ? '' : 's'}` : 'Working'}
          </span>
          <span className="block text-xs text-on-surface-variant">
            {!group ? 'The checks run within 30 seconds of a change.' : `Checked from the agent at ${new Date(checkedAt ?? '').toLocaleTimeString()}`}
          </span>
        </span>
        <CertChip site={site} />
      </div>
      {group && (
        <ul className="m-0 grid list-none grid-cols-[repeat(auto-fit,minmax(220px,1fr))] gap-2 p-0">
          {group.checks.map((c, i) => {
            const a = aspectOf(c.detail)
            const l = look[c.state]
            return (
              <li key={i} className={`flex items-start gap-3 rounded-[var(--radius-md3-l)] px-4 py-3 ${l.box}`}>
                <span className={`grid size-9 shrink-0 place-items-center rounded-full ${l.mark}`}>
                  <Icon name={a.icon} className="size-5" />
                </span>
                <span className="min-w-0">
                  <span className="flex items-center gap-1.5 text-xs font-medium tracking-wide text-on-surface-variant uppercase">
                    {a.label}
                    <Icon name={l.icon} className={`size-3.5 ${c.state === 'ok' ? 'text-success' : c.state === 'fail' ? 'text-error' : ''}`} />
                  </span>
                  <span className={`block text-sm break-words ${c.state === 'fail' ? 'text-error' : 'text-on-surface'}`}>{a.value}</span>
                </span>
              </li>
            )
          })}
        </ul>
      )}
    </Card>
  )
}

/**
 * /sites/<name> and /sites/new: the site, edited where it is shown. Its
 * health on top; then what it is, as fields: change one and a bar says so,
 * with Save and Discard. Saving applies at once. While nothing is changed
 * here, the fields follow the agent (another tab saving, a check).
 */
export function SitePage({ name, onChange }: { name?: string; onChange: () => void }) {
  const editing = name !== undefined
  const existing = useLoad<Site | null>(() => (editing ? api.site(name) : Promise.resolve(null)), [name], READS.sites)
  const zones = useLoad(() => api.sites().then((s) => s.zones))
  const checks = useLoad(() => (editing ? api.overview() : Promise.resolve(null)), [name], READS.checks)
  const [saved, setSaved] = useState<SiteInput>(blank)
  const [form, setForm] = useState<SiteInput>(blank)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const snack = useSnack()
  const confirm = useConfirm()
  const dirty = JSON.stringify(form) !== JSON.stringify(saved)

  useEffect(() => {
    if (!existing.data || existing.stale) return
    const { name, upstream, certificate, websocket_upstream, tls_insecure_upstream, aliases, block_exploits, max_body_mb, redirects, websocket_fallback } = existing.data
    const fresh = { name, upstream, certificate, websocket_upstream, tls_insecure_upstream, aliases: aliases ?? [], block_exploits, max_body_mb, redirects: redirects ?? [], websocket_fallback }
    setSaved(fresh)
    // What is being typed is never overwritten.
    setForm((f) => (JSON.stringify(f) === JSON.stringify(saved) ? fresh : f))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [existing.data, existing.stale])

  const set = <K extends keyof SiteInput>(k: K) => (v: SiteInput[K]) => setForm((f) => ({ ...f, [k]: v }))

  const submit = async (e?: FormEvent) => {
    e?.preventDefault()
    setBusy(true)
    setError('')
    try {
      const out = editing ? await api.updateSite(name, form) : await api.createSite(form)
      const now = out?.name ?? form.name
      snack(editing ? `Saved and applied: ${now}.` : `Created and applied: ${now}.`)
      setSaved(form)
      onChange()
      if (now !== name) navigate(siteHref(now))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      window.scrollTo({ top: 0, behavior: 'smooth' })
    } finally {
      setBusy(false)
    }
  }

  if (editing && existing.loading && !existing.data) return <Spinner />
  if (editing && (existing.error || !existing.data)) return <Banner tone="error">{existing.error || 'No such site.'}</Banner>
  const s = existing.data
  const z = zones.data ?? []
  const group = checks.data?.groups.find((g) => g.subject === name)
  const url = s ? `${s.https ? 'https' : 'http'}://${s.name}/` : ''

  return (
    <div className="max-w-[880px]">
      <PageHeader
        title={editing ? <span className="break-all">{name}</span> : 'New site'}
        subtitle={editing ? 'Change any field below, then save: it applies at once.' : 'A name, with its DNS record, forwarded to an upstream. Created and applied at once.'}
        actions={
          s && (
            <>
              <TonalButton icon="open" onClick={() => window.open(url, '_blank', 'noreferrer')}>
                Open
              </TonalButton>
              <IconButton
                icon="delete"
                label="Remove this site"
                tone="error"
                onClick={() =>
                  confirm.ask({
                    title: 'Remove this site?',
                    body: (
                      <p className="m-0">
                        <strong className="text-on-surface">{name}</strong> stops being served, and its DNS name stops resolving, at once.
                      </p>
                    ),
                    action: 'Remove',
                    run: async () => {
                      await api.deleteSite(name!)
                      snack(`Removed and applied: ${name}.`)
                      onChange()
                      navigate('/sites')
                    },
                  })
                }
              />
            </>
          )
        }
      />

      {s && <SiteStatus site={s} group={group} checkedAt={checks.data?.checked_at} />}

      {error && <Banner tone="error" className="mb-4">{error}</Banner>}
      <form onSubmit={submit} className="grid gap-4" data-tracked data-unsaved={dirty || undefined}>
        <Card>
          <h3 className="m-0 text-base font-medium">Where</h3>
          <p className="mt-1 mb-4 text-on-surface-variant">The name clients use, and where the agent forwards them.</p>
          <Field
            label="Domain name"
            value={form.name}
            onChange={set('name')}
            required
            autoFocus={!editing}
            help={editing ? 'Renaming moves its DNS record with it.' : z.length ? `Under ${z.join(' or ')}, e.g. app.${z[0]}` : undefined}
          />
          <Field
            label="Forward to"
            value={form.upstream}
            onChange={set('upstream')}
            mono
            required
            help="Scheme, host and port: http://10.0.50.7:3000 or https://host:8443"
          />
        </Card>
        <Card>
          <CertPicker name={form.name} value={form.certificate} onChange={set('certificate')} />
        </Card>
        <Card>
          <CardTitle description={`Other names, each redirected to ${form.name.trim() || 'this site'} with its path.`}>Aliases</CardTitle>
          <ListField
            label="Also answer"
            values={form.aliases}
            onChange={(v) => set('aliases')(v.map((a) => a.toLowerCase()))}
            placeholder={`e.g. ${shortName(form.name.trim()) || 'app'}${z[0] ? ` or old-${shortName(form.name.trim()) || 'app'}.${z[0]}` : ''}`}
            validate={(a) => aliasProblem(a, form.name, z)}
            empty="No alias."
            help={
              form.certificate
                ? 'A single word answers http://word/ only. A full name gets its DNS record and answers http and https: the certificate must cover it.'
                : 'A single word answers http://word/. A full name gets its DNS record.'
            }
          />
        </Card>
        <Card>
          <h3 className="m-0 text-base font-medium">Options</h3>
          <p className="mt-1 mb-2 text-on-surface-variant">Rarely needed.</p>
          <div className="divide-y divide-outline-variant">
            <Switch
              label="Don't verify the upstream's certificate"
              description="For an https upstream with a self-signed certificate (Proxmox, UniFi)."
              checked={form.tls_insecure_upstream}
              onChange={set('tls_insecure_upstream')}
            />
            <Switch
              label="Block common exploits"
              description="Refuses SQL or file injection attempts in the query string, and known attack tools, with 403: NPM's switch of the same name."
              checked={form.block_exploits}
              onChange={set('block_exploits')}
            />
          </div>
          <div className="mt-4 max-w-[16rem]">
            <Field
              label="Largest upload, in MiB"
              type="number"
              value={form.max_body_mb === 0 ? '' : String(form.max_body_mb)}
              onChange={(v) => set('max_body_mb')(Math.max(0, Math.floor(Number(v) || 0)))}
              help="Empty: no limit. Larger requests get 413."
            />
          </div>
          <div className="mt-4">
            <Field
              label="Websocket upstream (optional)"
              value={form.websocket_upstream}
              onChange={set('websocket_upstream')}
              mono
              help="Requests that upgrade to a websocket go there instead of the upstream above."
            />
            {form.websocket_upstream.trim() !== '' && (
              <Switch
                label="Hide the websocket upstream's errors"
                description="When it refuses a request, the site's own page is sent instead, as 404: a tunnel behind it shows nothing to a stranger."
                checked={form.websocket_fallback}
                onChange={set('websocket_fallback')}
              />
            )}
          </div>
        </Card>
        <Card>
          <CardTitle description="An exact path of this site sent elsewhere.">Redirects</CardTitle>
          <RedirectsField value={form.redirects} onChange={set('redirects')} />
        </Card>
        {s?.cert && (
          <p className="m-0 text-xs text-on-surface-variant">
            Certificate files: <Link to={certHref(s.cert.name)}>{s.cert.name}</Link>
          </p>
        )}
        {editing ? (
          dirty && (
            <div className="sticky bottom-4 z-20 flex flex-wrap items-center gap-3 rounded-[var(--radius-md3-l)] bg-inverse-surface px-4 py-3 text-inverse-on-surface shadow-lg [animation:rise_200ms_cubic-bezier(.2,0,0,1)]">
              <span className="flex-1 text-sm">Unsaved changes</span>
              <button
                type="button"
                onClick={() => {
                  setForm(saved)
                  setError('')
                }}
                className="state-layer h-10 cursor-pointer rounded-full border-0 bg-transparent px-4 text-sm font-medium text-inverse-primary"
              >
                Discard
              </button>
              <FilledButton type="submit" disabled={busy}>
                {busy ? 'Applying…' : 'Save and apply'}
              </FilledButton>
            </div>
          )
        ) : (
          <div className="flex justify-end gap-2">
            <TextButton to="/sites">Cancel</TextButton>
            <FilledButton type="submit" disabled={busy}>
              {busy ? 'Creating…' : 'Create site'}
            </FilledButton>
          </div>
        )}
      </form>
      {confirm.node}
    </div>
  )
}
