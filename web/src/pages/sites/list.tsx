import { useMemo, useState } from 'react'
import { api, type Site } from '../../api'
import { CertChip } from '../../components/cert-chip'
import { Icon } from '../../icons'
import {
  Banner,
  Chip,
  Empty,
  FilledButton,
  IconButton,
  List,
  ListRow,
  PageHeader,
  Scroll,
  SearchField,
  Spinner,
  Strong,
  plural,
  useConfirm,
  useLoad,
  useSnack,
} from '../../kit'
import { READS } from '../../live'
import { siteHref } from '../../router'

/** The URL an alias answers: a single label over plain HTTP only. */
function aliasURL(alias: string, https: boolean) {
  return `${https && alias.includes('.') ? 'https' : 'http'}://${alias}/`
}

/** /sites: every site, searched by name or upstream. */
export function Sites() {
  const { data, error, loading, reload } = useLoad('sites', () => api.sites(), [], READS.sites)
  const [q, setQ] = useState('')
  const snack = useSnack()
  const confirm = useConfirm()
  const rows = useMemo(
    () => (data?.sites ?? []).filter((s) => q === '' || s.name.includes(q.toLowerCase()) || s.upstream.includes(q)),
    [data, q],
  )

  const remove = (s: Site) =>
    confirm.remove({
      what: 'site',
      body: (
        <>
          <Strong>{s.name}</Strong> stops being served, and its DNS name stops resolving, at once.
        </>
      ),
      run: async () => {
        await api.deleteSite(s.name)
        snack(`Removed and applied: ${s.name}.`)
        reload()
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
                          {s.aliases.length === 1 ? 'alias' : 'aliases'} {s.aliases.join(', ')}
                        </Chip>
                      )}
                      {s.tls_insecure_upstream && <Chip tone="warn">upstream certificate not verified</Chip>}
                      {s.block_exploits && <Chip>blocks exploits</Chip>}
                      {s.max_body_mb > 0 && <Chip>uploads ≤ {s.max_body_mb} MiB</Chip>}
                      {(s.redirects ?? []).length > 0 && (
                        <Chip title={s.redirects.map((r) => `${r.path} → ${r.to}`).join('\n')}>{plural(s.redirects.length, 'redirect')}</Chip>
                      )}
                      {(s.health_checks ?? []).length > 0 && (
                        <Chip title={s.health_checks.map((k) => `GET ${k.path} → ${k.status ?? 'below 500'}`).join('\n')}>
                          {plural(s.health_checks.length, 'health check')}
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
