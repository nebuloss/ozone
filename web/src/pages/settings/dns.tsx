import { useEffect, useState, type FormEvent } from 'react'
import { api, type DNSSettings } from '../../api'
import { Banner, Card, Field, FormActions, ListField, PageHeader, Spinner, Switch, useAction, useSnack } from '../../kit'
import { isCIDR } from '../../validate'
import { useDNS } from '../dns/use-dns'

/** /settings/dns: whether the agent serves DNS, where, and to whom. */
export function DNSSettingsPage() {
  const dns = useDNS()
  const [form, setForm] = useState<DNSSettings | null>(null)
  const { run, busy, error } = useAction()
  const snack = useSnack()

  useEffect(() => {
    if (dns.data && !dns.stale && form === null) setForm({ enabled: dns.data.enabled, listen: dns.data.listen, allow: dns.data.allow, rate_limit: dns.data.rate_limit })
  }, [dns.data, dns.stale, form])

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!form) return
    void run(
      async () => {
        await api.dnsSettings(form)
        snack('DNS settings applied.')
      },
      { scrollUp: true },
    )
  }

  if (dns.error) return <Banner tone="error">{dns.error}</Banner>
  if (!form) return <Spinner />
  return (
    <div className="max-w-[720px]">
      <PageHeader title="DNS" subtitle="Whether this agent answers DNS, on which addresses, and for which clients. Applied at once when you save." />
      {error && <Banner tone="error" className="mb-5">{error}</Banner>}
      <form onSubmit={submit} className="grid gap-4">
        <Card>
          <Switch
            label="Serve DNS"
            description="Off: the agent answers no DNS at all; sites are still served."
            checked={form.enabled}
            onChange={(enabled) => setForm((f) => f && { ...f, enabled })}
          />
        </Card>
        <Card>
          <ListField
            label="Listen addresses"
            values={form.listen}
            onChange={(listen) => setForm((f) => f && { ...f, listen })}
            placeholder="e.g. 10.0.50.63"
            validate={isCIDR}
            empty="The agent's address."
            help="Addresses DNS is served on, UDP and TCP port 53."
          />
          <ListField
            label="Allowed clients"
            values={form.allow}
            onChange={(allow) => setForm((f) => f && { ...f, allow })}
            placeholder="e.g. 10.0.50.0/24"
            validate={isCIDR}
            empty="Nobody: every query is refused."
            help="Clients (address or CIDR) that may query. Others are refused."
          />
        </Card>
        <Card>
          <div className="max-w-[18rem]">
            <Field
              label="Queries a second per client"
              type="number"
              value={form.rate_limit === 0 ? '' : String(form.rate_limit)}
              onChange={(v) => setForm((f) => f && { ...f, rate_limit: Math.max(0, Math.floor(Number(v) || 0)) })}
              help="Past it, REFUSED, with a burst of twice that. Empty: no limit. Raise it for an agent that forwards a whole zone here."
            />
          </div>
        </Card>
        <FormActions busy={busy} cancel="/settings" />
      </form>
    </div>
  )
}
