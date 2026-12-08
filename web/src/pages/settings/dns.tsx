import { api, type DNSSettings } from '../../api'
import { Banner, Card, Field, ListField, PageHeader, Spinner, Switch, UnsavedBar, useEditForm } from '../../kit'
import { isCIDR } from '../../validate'
import { useDNS } from '../dns/use-dns'

/** /settings/dns: whether the agent serves DNS, where, and to whom. */
export function DNSSettingsPage() {
  const dns = useDNS()
  const { form, set, dirty, seeded, busy, error, discard, formProps } = useEditForm({
    source: dns,
    pick: (d): DNSSettings => ({ enabled: d.enabled, listen: d.listen, allow: d.allow, rate_limit: d.rate_limit }),
    blank: { enabled: false, listen: [], allow: [], rate_limit: 0 },
    save: (form) => api.dnsSettings(form),
    done: () => 'DNS settings applied.',
  })

  if (dns.error) return <Banner tone="error">{dns.error}</Banner>
  if (!seeded) return <Spinner />
  return (
    <div className="max-w-[720px]">
      <PageHeader title="DNS" subtitle="Whether this agent answers DNS, on which addresses, and for which clients. Applied at once when you save." />
      {error && <Banner tone="error" className="mb-5">{error}</Banner>}
      <form {...formProps} className="grid gap-4">
        <Card>
          <Switch
            label="Serve DNS"
            description="Off: the agent answers no DNS at all; sites are still served."
            checked={form.enabled}
            onChange={set('enabled')}
          />
        </Card>
        <Card>
          <ListField
            label="Listen addresses"
            values={form.listen}
            onChange={set('listen')}
            placeholder="e.g. 10.0.50.63"
            validate={isCIDR}
            empty="The agent's address."
            help="Addresses DNS is served on, UDP and TCP port 53."
          />
          <ListField
            label="Allowed clients"
            values={form.allow}
            onChange={set('allow')}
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
              onChange={(v) => set('rate_limit')(Math.max(0, Math.floor(Number(v) || 0)))}
              help="Past it, REFUSED, with a burst of twice that. Empty: no limit. Raise it for an agent that forwards a whole zone here."
            />
          </div>
        </Card>
        {dirty && <UnsavedBar busy={busy} onDiscard={discard} />}
      </form>
    </div>
  )
}
