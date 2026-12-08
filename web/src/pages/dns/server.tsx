import { useEffect, useState, type FormEvent } from 'react'
import { api, type ServerInput, type Upstream } from '../../api'
import {
  Banner,
  Card,
  CardTitle,
  Empty,
  Field,
  FormActions,
  IconButton,
  ListField,
  PageHeader,
  SelectField,
  Spinner,
  Strong,
  Switch,
  TonalButton,
  useAction,
  useConfirm,
  useSnack,
} from '../../kit'
import { dnsHref, dnsSearchHref } from '../../route'
import { navigate, useLocation } from '../../router'
import { isCIDR, isName } from '../../validate'
import { useDNS } from './use-dns'

const blankServer: ServerInput = { name: '', upstreams: [{ proto: 'udp', addr: '' }], names: [], except: [], reject: [], no_fallback: false, position: 0 }

/** An upstream's address as host and port; the port is '' when unset. */
function splitAddr(addr: string): { host: string; port: string } {
  const v6 = /^\[(.*)\](?::(\d*))?$/.exec(addr)
  if (v6) return { host: v6[1]!, port: v6[2] ?? '' }
  const i = addr.lastIndexOf(':')
  if (i > 0 && addr.indexOf(':') === i) return { host: addr.slice(0, i), port: addr.slice(i + 1) }
  return { host: addr, port: '' }
}

function joinAddr(host: string, port: string): string {
  const h = host.trim()
  const p = port.trim()
  if (p === '') return h
  return h.includes(':') ? `[${h}]:${p}` : `${h}:${p}`
}

const defaultPort = (proto: string) => (proto === 'tls' ? '853' : '53')

function UpstreamsField({ value, onChange }: { value: Upstream[]; onChange: (v: Upstream[]) => void }) {
  const set = (i: number, u: Partial<Upstream>) => onChange(value.map((x, j) => (j === i ? { ...x, ...u } : x)))
  return (
    <div>
      <div className="grid gap-3">
        {value.map((u, i) => {
          const { host, port } = splitAddr(u.addr)
          const proto = (u.proto || 'udp') as 'udp' | 'tcp' | 'tls'
          return (
            <div key={i} className="rounded-[var(--radius-md3-l)] bg-surface-lowest p-3 pb-0">
              <div className="grid grid-cols-[8rem_minmax(0,1fr)_7rem_auto] items-start gap-3 max-sm:grid-cols-[minmax(0,1fr)_6rem_auto]">
                <span className="max-sm:col-span-3">
                  <SelectField
                    label="Protocol"
                    value={proto}
                    onChange={(p) => set(i, { proto: p, server_name: p === 'tls' ? u.server_name : '' })}
                    options={[
                      { id: 'udp', label: 'UDP' },
                      { id: 'tcp', label: 'TCP' },
                      { id: 'tls', label: 'DNS over TLS' },
                    ]}
                  />
                </span>
                <Field label="Address" value={host} onChange={(h) => set(i, { addr: joinAddr(h, port) })} mono required />
                <Field
                  label="Port"
                  value={port}
                  onChange={(p) => set(i, { addr: joinAddr(host, p.replace(/\D/g, '')) })}
                  mono
                  help={port === '' ? `Default ${defaultPort(proto)}` : undefined}
                />
                <span className="pt-2">
                  <IconButton icon="delete" label="Remove this upstream" tone="error" onClick={() => onChange(value.filter((_, j) => j !== i))} />
                </span>
              </div>
              {proto === 'tls' && (
                <Field
                  label="TLS server name"
                  value={u.server_name ?? ''}
                  onChange={(server_name) => set(i, { server_name })}
                  mono
                  help="The name its certificate is checked against, e.g. cloudflare-dns.com."
                />
              )}
            </div>
          )
        })}
      </div>
      <div className="mt-3">
        <TonalButton icon="add" onClick={() => onChange([...value, { proto: 'udp', addr: '' }])}>
          Add an address
        </TonalButton>
      </div>
    </div>
  )
}

/** /dns/servers/<name> and /dns/servers/new */
export function ServerPage({ name }: { name: string }) {
  const creating = name === 'new'
  const { query } = useLocation()
  const { data, error: loadError, loading, stale } = useDNS()
  const existing = data?.servers.find((x) => x.name === name)
  const [form, setForm] = useState<ServerInput>(() => ({ ...blankServer, name: creating ? (query.get('name') ?? '') : '' }))
  const { run, busy, error } = useAction()
  const snack = useSnack()
  const confirm = useConfirm()
  // The form starts from the server once, not each time the DNS is read
  // again (any change to it reads it afresh), so what is being typed is
  // never overwritten.
  const [seeded, setSeeded] = useState(false)
  useEffect(() => {
    if (existing && !stale && !seeded) {
      const { id: _id, ...rest } = existing
      setForm(rest)
      setSeeded(true)
    }
  }, [existing, stale, seeded])

  const set = <K extends keyof ServerInput>(k: K) => (v: ServerInput[K]) => setForm((f) => ({ ...f, [k]: v }))
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const clean = { ...form, upstreams: form.upstreams.filter((u) => u.addr.trim() !== '') }
    void run(
      async () => {
        const saved = existing ? await api.updateServer(existing.id, clean) : await api.createServer(clean)
        snack(`Saved and applied: ${saved?.name ?? clean.name}.`)
        setSeeded(false)
        navigate(dnsHref('servers', saved?.name ?? clean.name))
      },
      { scrollUp: true },
    )
  }

  if (loadError) return <Banner tone="error">{loadError}</Banner>
  if (loading && !data) return <Spinner />
  if (!creating && !existing) return <Empty>No server is called {name}.</Empty>
  const isDefault = form.names.length === 0

  return (
    <div className="max-w-[860px]">
      <PageHeader
        title={creating ? 'New server' : existing!.name}
        subtitle={isDefault ? 'Used for every name no other server is filtered for.' : `Used only for ${form.names.join(', ')}.`}
        actions={
          existing && (
            <>
              <TonalButton icon="search" to={dnsSearchHref(existing.names[0] ?? '', `server:${existing.id}`)}>
                Ask {existing.name}
              </TonalButton>
              <IconButton
                icon="delete"
                label="Remove this server"
                tone="error"
                onClick={() =>
                  confirm.remove({
                    what: 'server',
                    body: (
                      <>
                        The names <Strong>{existing.name}</Strong> answers go to the default servers, at once.
                      </>
                    ),
                    run: async () => {
                      await api.deleteServer(existing.id)
                      snack(`Removed ${existing.name}.`)
                      navigate('/dns')
                    },
                  })
                }
              />
            </>
          )
        }
      />
      {error && <Banner tone="error" className="mb-5">{error}</Banner>}
      <form onSubmit={submit} className="grid gap-4">
        <Card>
          <CardTitle description="A name to find it by in this interface, the logs and the lookups, and the addresses the agent queries, in order.">
            Server
          </CardTitle>
          <Field label="Name" value={form.name} onChange={set('name')} required autoFocus={creating} help="e.g. Cloudflare, Quad9, ZEETIM-DNS." />
          <UpstreamsField value={form.upstreams} onChange={set('upstreams')} />
        </Card>
        <Card>
          <CardTitle description="Optional. Without any, this server is used for every name, unless a server with a matching domain filter takes it.">
            Domain filter
          </CardTitle>
          <ListField
            label="Use this server only for"
            values={form.names}
            onChange={set('names')}
            placeholder="e.g. insia.net"
            validate={isName}
            empty="Every name."
            help="Each domain covers itself and every name under it."
          />
          {!isDefault && (
            <Switch
              label="Never fall back to the other servers"
              description="When this server fails, answer SERVFAIL: these domains never leave for the internet."
              checked={form.no_fallback}
              onChange={set('no_fallback')}
            />
          )}
        </Card>
        <Card>
          <CardTitle description="Optional. Names this server is never asked about: they go to the next server whose filters match.">Exclusion filter</CardTitle>
          <ListField
            label="Never use this server for"
            values={form.except}
            onChange={set('except')}
            placeholder="e.g. hermes.insia.net"
            validate={isName}
            empty="No exclusion."
            help="Each name covers itself and every name under it."
          />
        </Card>
        <Card>
          <CardTitle description="Optional. An answer containing an address in these ranges is discarded, and the server counts as having failed.">
            Response filter
          </CardTitle>
          <ListField
            label="Reject answers in"
            values={form.reject}
            onChange={set('reject')}
            placeholder="e.g. 192.168.1.0/24"
            validate={isCIDR}
            empty="Every answer is accepted."
            help="An address or a CIDR range, IPv4 or IPv6, e.g. a public server must not answer with a private address."
          />
        </Card>
        <FormActions busy={busy} cancel="/dns" />
      </form>
      {confirm.node}
    </div>
  )
}
