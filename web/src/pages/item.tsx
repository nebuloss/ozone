import { type ReactNode } from 'react'
import { api, type Cert, type Site } from '../api'
import { Banner, Card, CardTitle, Chip, Empty, List, ListRow, PageHeader, SectionTitle, Spinner, useLoad } from '../kit'
import { READS } from '../live'
import { siteHref } from '../router'
import { Expiry, Files } from './certificates'

/*
 * The overview of one certificate: what it holds, its files, and the
 * sites that use it. Read-only: config.yaml names it.
 */

/** A label and its value, one line of a definition list. */
function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid gap-x-6 gap-y-0.5 border-outline-variant py-2.5 sm:grid-cols-[14rem_1fr] [&+&]:border-t">
      <dt className="text-sm text-on-surface-variant">{label}</dt>
      <dd className="m-0 min-w-0 break-words">{children}</dd>
    </div>
  )
}

export function CertOverview({ name }: { name: string }) {
  const cert = useLoad<Cert>(() => api.certificate(name), [name], READS.certificates)
  const sites = useLoad(() => api.sites(), [], READS.sites)
  if (cert.loading && !cert.data) return <Spinner />
  if (cert.error || !cert.data) return <Banner tone="error">{cert.error || 'No such certificate.'}</Banner>
  const c = cert.data

  return (
    <>
      <PageHeader
        title={c.name}
        subtitle="A pair of files on the agent, written by Certimate and reloaded when they change. Read-only here: config.yaml names it."
      />
      <div className="grid max-w-[960px] gap-4">
        <Card>
          <CardTitle>What it holds</CardTitle>
          {c.error ? (
            <Banner tone="error">{c.error}</Banner>
          ) : (
            <dl className="m-0">
              <Row label="Names">
                <span className="flex flex-wrap gap-1.5">
                  {c.names.map((n) => (
                    <Chip key={n} tone="accent" mono>
                      {n}
                    </Chip>
                  ))}
                </span>
              </Row>
              <Row label="Valid until">
                <Expiry c={c} />
              </Row>
              <Row label="Issued by">{c.issuer || 'unknown'}</Row>
            </dl>
          )}
        </Card>
        <Card>
          <CardTitle>Files</CardTitle>
          <Files c={c} />
          <p className="mt-3 mb-0 text-xs text-on-surface-variant">
            Named in config.yaml: provisioning owns these files, so they are changed there.
          </p>
        </Card>
        <CertSites cert={c} sites={sites.data?.sites ?? null} error={sites.error} />
      </div>
    </>
  )
}

/** Who serves the certificate, and who could. */
function CertSites({ cert, sites, error }: { cert: Cert; sites: Site[] | null; error: string }) {
  const using = sites?.filter((s) => s.certificate === cert.name) ?? []
  const could = sites?.filter((s) => s.certificate !== cert.name && covers(cert.names ?? [], s.name)) ?? []
  if (error) return <Banner tone="error">{error}</Banner>
  if (sites === null) return <Spinner />
  return (
    <>
      <section>
        <SectionTitle aside={<Chip>{using.length}</Chip>}>Sites using it</SectionTitle>
        {using.length === 0 ? <Empty>No site uses {cert.name}.</Empty> : <SiteList sites={using} />}
      </section>
      {could.length > 0 && (
        <section>
          <SectionTitle aside={<Chip>{could.length}</Chip>}>Covered by it, using another or none</SectionTitle>
          <SiteList sites={could} />
        </section>
      )}
    </>
  )
}

function SiteList({ sites }: { sites: Site[] }) {
  return (
    <List>
      {sites.map((s) => (
        <ListRow
          key={s.name}
          icon={s.https ? 'lock' : 'lockOpen'}
          tone={s.https ? 'primary' : 'plain'}
          title={s.name}
          to={siteHref(s.name)}
          sub={<span className="font-mono text-[13px] break-all">{s.upstream}</span>}
          chips={s.https && s.certificate ? <Chip icon="cert">{s.certificate}</Chip> : undefined}
        />
      ))}
    </List>
  )
}

/** The browser's rule: a wildcard covers exactly one label. */
function covers(names: string[], host: string) {
  return names.some((n) => {
    if (n === host) return true
    if (!n.startsWith('*.')) return false
    const dot = host.indexOf('.')
    return dot > 0 && host.slice(dot + 1) === n.slice(2)
  })
}
