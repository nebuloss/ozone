import { useState, type ReactNode } from 'react'
import { api, type Group, type Overview as OverviewData } from '../api'
import { Icon, type IconName } from '../icons'
import { Banner, Card, CardTitle, FilledButton, PageHeader, SectionTitle, Spinner, useLoad, useSnack, fmtDay } from '../kit'
import { READS } from '../live'
import { RecentRequests } from './logs'
import { dnsHref } from '../route'
import { Link, siteHref } from '../router'

function Tile({
  icon,
  label,
  value,
  sub,
  tone,
  to,
}: {
  icon: IconName
  label: string
  value: ReactNode
  sub: ReactNode
  tone?: 'ok' | 'bad' | 'warn'
  to?: string
}) {
  const look =
    tone === 'ok'
      ? 'bg-success-container text-on-success-container'
      : tone === 'bad'
        ? 'bg-error-container text-on-error-container'
        : tone === 'warn'
          ? 'bg-warning-container text-on-warning-container'
          : 'bg-surface-low'
  const body = (
    <>
      <span className={`flex items-center gap-2 font-medium ${tone ? 'opacity-85' : 'text-on-surface-variant'}`}>
        <Icon name={icon} />
        {label}
      </span>
      <span className="text-[32px] leading-10">{value}</span>
      <span className={`text-xs ${tone ? 'opacity-85' : 'text-on-surface-variant'}`}>{sub}</span>
    </>
  )
  const cls = `flex flex-col gap-1 rounded-[var(--radius-md3-l)] px-5 py-4 ${look}`
  return to ? (
    <Link to={to} className={`state-layer text-inherit no-underline ${cls}`}>
      {body}
    </Link>
  ) : (
    <div className={cls}>{body}</div>
  )
}

function groupHref(g: Group) {
  if (g.kind === 'site') return siteHref(g.subject)
  if (g.kind === 'forwarder') return g.subject.startsWith('server ') ? dnsHref('servers', g.subject.slice(7)) : '/dns'
  return undefined
}

export function GroupCard({ g, link = true }: { g: Group; link?: boolean }) {
  const bad = g.state === 'fail'
  const href = groupHref(g)
  return (
    <Card className={bad ? 'shadow-[inset_0_0_0_1px_var(--color-error)]' : ''}>
      <CardTitle
        icon={
          <span className={`flex size-10 items-center justify-center rounded-full ${bad ? 'bg-error-container text-on-error-container' : 'bg-success-container text-on-success-container'}`}>
            <Icon name={bad ? 'fail' : 'ok'} />
          </span>
        }
        aside={href && link ? <Link to={href} className="text-sm">Open</Link> : undefined}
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
  return useLoad<OverviewData>(() => api.overview(), [], READS.overview)
}

/**
 * Saving applies at once, so this is for one case only: the agent runs
 * something other than what is saved (it restarted with an older
 * configuration, or Caddy was changed by hand). Shown only then.
 */
export function ApplySaved({ onDone }: { onDone?: () => void }) {
  const snack = useSnack()
  const [busy, setBusy] = useState(false)
  return (
    <FilledButton
      icon="forward"
      disabled={busy}
      onClick={async () => {
        setBusy(true)
        try {
          await api.apply()
          snack('The saved configuration is applied.')
          onDone?.()
        } catch (e) {
          snack(e instanceof Error ? e.message : String(e), 'error')
        } finally {
          setBusy(false)
        }
      }}
    >
      {busy ? 'Applying…' : 'Apply the saved configuration'}
    </FilledButton>
  )
}

export function Overview({ onChange }: { onChange: () => void }) {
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
            <ApplySaved onDone={onChange} />
          </div>
        </Banner>
      )}
      {error && <Banner tone="error" className="mb-6">{error}</Banner>}
      {loading && !data && <Spinner label="Running the checks" />}
      {data && (
        <>
          {data.error && <Banner tone="error" className="mb-6">{data.error}</Banner>}
          <div className="mb-6 grid grid-cols-[repeat(auto-fit,minmax(210px,1fr))] gap-3">
            {data.problems === 0 ? (
              <Tile icon="ok" label="Health" value="All good" sub="Every check passes." tone="ok" />
            ) : (
              <Tile icon="fail" label="Health" value={`${data.problems} problem${data.problems === 1 ? '' : 's'}`} sub="Listed below." tone="bad" />
            )}
            <Tile icon="globe" label="Sites" value={data.sites} sub={`${data.https} over HTTPS`} to="/sites" />
            {data.next_expiry ? (
              <Tile
                icon="cert"
                label="Next expiry"
                value={`${data.next_expiry.days_left} days`}
                sub={`${data.next_expiry.name}, ${fmtDay(data.next_expiry.not_after)}`}
                tone={data.next_expiry.expired ? 'bad' : data.next_expiry.soon ? 'warn' : undefined}
                to="/certificates"
              />
            ) : (
              <Tile icon="cert" label="Certificates" value={data.certificates} sub="none readable" to="/certificates" />
            )}
            {data.dns ? (
              <Tile
                icon="dns"
                label="DNS"
                value={`${data.dns.listen.length} address${data.dns.listen.length === 1 ? '' : 'es'}`}
                sub={`${data.dns.listen.join(', ')} · ${data.dns.forwarders} server${data.dns.forwarders === 1 ? '' : 's'}`}
                to="/dns"
              />
            ) : (
              <Tile icon="dns" label="DNS" value="Off" sub="This agent serves no DNS." />
            )}
          </div>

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

