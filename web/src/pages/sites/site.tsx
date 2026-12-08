import { useEffect, useState, type FormEvent } from 'react'
import { api, type CheckState, type Group, type Site, type SiteInput } from '../../api'
import { CertChip } from '../../components/cert-chip'
import { Icon, type IconName } from '../../icons'
import {
  Avatar,
  Banner,
  Card,
  CardTitle,
  Field,
  FormActions,
  IconButton,
  ListField,
  PageHeader,
  Spinner,
  Strong,
  Switch,
  TonalButton,
  UnsavedBar,
  plural,
  useAction,
  useConfirm,
  useLoad,
  useSnack,
  type MarkTone,
} from '../../kit'
import { READS } from '../../live'
import { Link, certHref, navigate, siteHref } from '../../router'
import { CertPicker, RedirectsField } from './fields'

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

/** A name's first label: what an alias of it would most likely be. */
const shortName = (name: string) => name.split('.')[0]

/** Why an alias can't be added, or ''. */
function aliasProblem(a: string, site: string, zones: string[]) {
  a = a.toLowerCase()
  if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/.test(a)) return `${a} is not a host name.`
  if (a === site.trim().toLowerCase()) return `${a} is the site's own name.`
  if (a.includes('.') && zones.length && !zones.some((z) => a === z || a.endsWith('.' + z)))
    return `${a} is not under ${zones.join(' or ')}: use a single word or a name under it.`
  return ''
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
  const look: Record<CheckState, { box: string; mark: MarkTone; icon: IconName }> = {
    ok: { box: 'bg-surface-lowest', mark: 'ok', icon: 'ok' },
    fail: { box: 'bg-error-container/60 shadow-[inset_0_0_0_1px_var(--color-error)]', mark: 'fail', icon: 'fail' },
    info: { box: 'bg-surface-lowest', mark: 'plain', icon: 'info' },
  }
  return (
    <Card className="mb-4">
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <Avatar icon={!group ? 'info' : failing > 0 ? 'fail' : 'ok'} tone={!group ? 'plain' : failing > 0 ? 'fail' : 'ok'} />
        <span className="min-w-0 flex-1">
          <span className="block text-base font-medium text-on-surface">
            {!group ? 'Not checked yet' : failing > 0 ? plural(failing, 'problem') : 'Working'}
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
                <Avatar size="sm" icon={a.icon} tone={l.mark} />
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
export function SitePage({ name }: { name?: string }) {
  const editing = name !== undefined
  const existing = useLoad<Site | null>(() => (editing ? api.site(name) : Promise.resolve(null)), [name], READS.sites)
  const zones = useLoad(() => api.sites().then((s) => s.zones))
  const checks = useLoad(() => (editing ? api.overview() : Promise.resolve(null)), [name], READS.checks)
  const [saved, setSaved] = useState<SiteInput>(blank)
  const [form, setForm] = useState<SiteInput>(blank)
  const { run, busy, error, setError } = useAction()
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

  const submit = (e: FormEvent) => {
    e.preventDefault()
    void run(
      async () => {
        const out = editing ? await api.updateSite(name, form) : await api.createSite(form)
        const now = out?.name ?? form.name
        snack(editing ? `Saved and applied: ${now}.` : `Created and applied: ${now}.`)
        setSaved(form)
        if (now !== name) navigate(siteHref(now))
      },
      { scrollUp: true },
    )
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
                  confirm.remove({
                    what: 'site',
                    body: (
                      <>
                        <Strong>{name}</Strong> stops being served, and its DNS name stops resolving, at once.
                      </>
                    ),
                    run: async () => {
                      await api.deleteSite(name!)
                      snack(`Removed and applied: ${name}.`)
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
            <UnsavedBar
              busy={busy}
              onDiscard={() => {
                setForm(saved)
                setError('')
              }}
            />
          )
        ) : (
          <FormActions busy={busy} cancel="/sites" label="Create site" busyLabel="Creating…" />
        )}
      </form>
      {confirm.node}
    </div>
  )
}
