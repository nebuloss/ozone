import { api, type Session } from '../../api'
import { Banner, Card, CardTitle, Fact, Facts, ListField, PageHeader, Spinner, UnsavedBar, useEditForm, useLoad } from '../../kit'
import { READS } from '../../live'
import { isCIDR } from '../../validate'
import { TokensCard } from './tokens'

/**
 * /settings itself: the general settings. Who the agent is (provisioning's, read-only), the
 * load balancers it trusts with a PROXY header, API tokens, and the account.
 */
export function GeneralPage({ session }: { session: Session }) {
  const loaded = useLoad('settings', () => api.settings(), [], READS.config)
  const { form, set, dirty, seeded, busy, error, discard, formProps } = useEditForm({
    source: loaded,
    pick: (d) => ({ proxy_protocol: d.proxy_protocol }),
    blank: { proxy_protocol: [] as string[] },
    save: (form) => api.saveSettings(form),
    done: () => 'Saved and applied.',
  })

  return (
    <div className="grid max-w-[720px] gap-4">
      <PageHeader title="Settings" subtitle="This agent, the load balancers it trusts, API tokens, and the account. The rest is a page each, beside." />
      <Card>
        <CardTitle description="Set by provisioning in config.yaml, and changed on the agent.">This agent</CardTitle>
        <Facts>
          <Fact label="Name">{session.agent?.name ?? 'unknown'}</Fact>
          <Fact label="Address">
            <code className="font-mono">{session.agent?.address ?? 'unknown'}</code>
          </Fact>
          <Fact label="Version">
            <code className="font-mono">{session.version}</code>
          </Fact>
        </Facts>
      </Card>
      <Card>
        <CardTitle description="Load balancers allowed to send a PROXY header on port 443, so the sites see the real client address. A PROXY header from anyone else is rejected.">
          PROXY protocol
        </CardTitle>
        {loaded.error && <Banner tone="error" className="mb-4">{loaded.error}</Banner>}
        {error && <Banner tone="error" className="mb-4">{error}</Banner>}
        {!seeded ? (
          !loaded.error && <Spinner />
        ) : (
          <form {...formProps}>
            <ListField
              label="Trusted sources"
              values={form.proxy_protocol}
              onChange={set('proxy_protocol')}
              placeholder="e.g. 10.0.40.10 or 10.0.40.0/24"
              validate={isCIDR}
              empty="None: no PROXY header is accepted."
            />
            {dirty && (
              <div className="mt-4">
                <UnsavedBar busy={busy} onDiscard={discard} />
              </div>
            )}
          </form>
        )}
      </Card>
      <TokensCard />
      <Card>
        <CardTitle description="One password guards this UI. It is set on the agent, never here.">Account</CardTitle>
        <p className="m-0 text-sm">
          To change it, run <code className="font-mono text-on-surface">ozone passwd</code> on the agent: every open session ends.
        </p>
      </Card>
    </div>
  )
}
