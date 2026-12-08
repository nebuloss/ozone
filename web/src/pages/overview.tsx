import { api, type Group, type Overview as OverviewData } from '../api'
import { ApplySaved } from '../components/apply-saved'
import { Icon } from '../icons'
import { Avatar, Banner, Card, CardTitle, PageHeader, SectionTitle, Spinner, StatTile, TileGrid, fmtDay, plural, useLoad } from '../kit'
import { READS } from '../live'
import { RecentRequests } from './logs/table'
import { dnsHref } from '../route'
import { Link, siteHref } from '../router'

function groupHref(g: Group) {
  if (g.kind === 'site') return siteHref(g.subject)
  if (g.kind === 'server') return g.subject.startsWith('server ') ? dnsHref('servers', g.subject.slice(7)) : '/dns'
  return undefined
}

function GroupCard({ g }: { g: Group }) {
  const bad = g.state === 'fail'
  const href = groupHref(g)
  return (
    <Card className={bad ? 'shadow-[inset_0_0_0_1px_var(--color-error)]' : ''}>
      <CardTitle
        icon={<Avatar icon={bad ? 'fail' : 'ok'} tone={bad ? 'bad' : 'ok'} />}
        aside={href ? <Link to={href} className="text-sm">Open</Link> : undefined}
      >
        <span className="block truncate" title={g.subject}>
          {g.subject}
        </span>
      </CardTitle>
      <ul className="m-0 list-none p-0">
        {g.checks.map((c, i) => (
          <li key={i} className={`flex items-start gap-2 py-0.5 break-words ${c.state === 'fail' ? 'text-error' : c.state === 'info' ? 'text-on-surface-variant' : ''}`}>
            <Icon name={c.state === 'ok' ? 'ok' : c.state === 'fail' ? 'fail' : 'info'} className={`mt-px size-[18px] ${c.state === 'ok' ? 'text-success' : ''}`} />
            <span className="min-w-0">{c.detail}</span>
          </li>
        ))}
      </ul>
    </Card>
  )
}

/** The last report at once, and each new one as the agent runs it. */
function useOverview() {
  return useLoad<OverviewData>('overview', () => api.overview(), [], READS.overview)
}

export function Overview() {
  const { data, error, loading } = useOverview()
  const problems = data?.groups.filter((g) => g.state === 'fail') ?? []
  const drifted = problems.some((g) => g.kind === 'agent' && g.checks.some((c) => c.state === 'fail' && c.detail.includes("isn't applied")))
  return (
    <>
      <PageHeader title="Summary" subtitle="What the agent serves right now, checked from the agent itself." />
      {drifted && (
        <Banner tone="warn" className="mb-6">
          <div className="flex flex-wrap items-center gap-3">
            <span className="min-w-0 flex-1">
              The agent runs a different configuration from the one saved here: it restarted with an older one, or was changed by hand.
            </span>
            <ApplySaved />
          </div>
        </Banner>
      )}
      {error && <Banner tone="error" className="mb-6">{error}</Banner>}
      {loading && !data && <Spinner label="Running the checks" />}
      {data && (
        <>
          {data.error && <Banner tone="error" className="mb-6">{data.error}</Banner>}
          <TileGrid className="mb-6">
            {data.problems === 0 ? (
              <StatTile size="lg" icon="ok" label="Health" value="All good" hint="Every check passes." tone="ok" />
            ) : (
              <StatTile size="lg" icon="fail" label="Health" value={plural(data.problems, 'problem')} hint="Listed below." tone="bad" />
            )}
            <StatTile size="lg" icon="globe" label="Sites" value={data.sites} hint={`${data.https} over HTTPS`} to="/sites" />
            {data.next_expiry ? (
              <StatTile
                size="lg"
                icon="cert"
                label="Next expiry"
                value={`${data.next_expiry.days_left} days`}
                hint={`${data.next_expiry.name}, ${fmtDay(data.next_expiry.not_after)}`}
                tone={data.next_expiry.expired ? 'bad' : data.next_expiry.soon ? 'warn' : undefined}
                to="/certificates"
              />
            ) : (
              <StatTile size="lg" icon="cert" label="Certificates" value={data.certificates} hint="none readable" to="/certificates" />
            )}
            {data.dns ? (
              <StatTile
                size="lg"
                icon="dns"
                label="DNS"
                value={plural(data.dns.listen.length, 'address', 'addresses')}
                hint={`${data.dns.listen.join(', ')} · ${plural(data.dns.servers, 'server')}`}
                to="/dns"
              />
            ) : (
              <StatTile size="lg" icon="dns" label="DNS" value="Off" hint="This agent serves no DNS." />
            )}
          </TileGrid>

          {problems.length > 0 && (
            <>
              <SectionTitle>Problems</SectionTitle>
              <div className="grid grid-cols-[repeat(auto-fill,minmax(320px,1fr))] items-start gap-3">
                {problems.map((g) => (
                  <GroupCard key={g.subject} g={g} />
                ))}
              </div>
            </>
          )}
          <p className={`${problems.length > 0 ? 'mt-4' : 'mt-0'} mb-0 text-xs text-on-surface-variant`}>
            Checked {new Date(data.checked_at).toLocaleTimeString()} · {data.groups.length - problems.length} of {data.groups.length} checks pass · <Link to="/settings/diagnostics">Diagnostics</Link>
          </p>
        </>
      )}
      <div className="mt-6 flex min-h-0 flex-1 flex-col">
        <RecentRequests />
      </div>
    </>
  )
}
