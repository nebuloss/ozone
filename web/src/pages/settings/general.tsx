import { useEffect, useState, type FormEvent } from 'react'
import { api, type Session } from '../../api'
import { Banner, Card, CardTitle, Fact, Facts, FormActions, ListField, PageHeader, Spinner, useAction, useLoad, useSnack } from '../../kit'
import { READS } from '../../live'
import { isCIDR } from '../../validate'

/**
 * /settings itself: the general settings. Who the agent is (provisioning's, read-only), the
 * load balancers it trusts with a PROXY header, and the account.
 */
export function GeneralPage({ session }: { session: Session }) {
  const loaded = useLoad(() => api.settings(), [], READS.config)
  const [proxy, setProxy] = useState<string[] | null>(null)
  const { run, busy, error } = useAction()
  const snack = useSnack()
  useEffect(() => {
    if (loaded.data && !loaded.stale && proxy === null) setProxy(loaded.data.proxy_protocol)
  }, [loaded.data, loaded.stale, proxy])

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!proxy) return
    void run(async () => {
      const saved = await api.saveSettings({ proxy_protocol: proxy })
      setProxy(saved.proxy_protocol)
      snack('Saved and applied.')
    })
  }

  return (
    <div className="grid max-w-[720px] gap-4">
      <PageHeader title="Settings" subtitle="This agent, the load balancers it trusts, and the account. The rest is a page each, beside." />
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
        {proxy === null ? (
          !loaded.error && <Spinner />
        ) : (
          <form onSubmit={submit}>
            <ListField
              label="Trusted sources"
              values={proxy}
              onChange={setProxy}
              placeholder="e.g. 10.0.40.10 or 10.0.40.0/24"
              validate={isCIDR}
              empty="None: no PROXY header is accepted."
            />
            <FormActions busy={busy} className="mt-4" />
          </form>
        )}
      </Card>
      <Card>
        <CardTitle description="One password guards this UI. It is set on the agent, never here.">Account</CardTitle>
        <p className="m-0 text-sm">
          To change it, run <code className="font-mono text-on-surface">ozone passwd</code> on the agent: every open session ends.
        </p>
      </Card>
    </div>
  )
}
