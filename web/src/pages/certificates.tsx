import { useMemo, useState } from 'react'
import { api, type Cert } from '../api'
import { Icon } from '../icons'
import { Banner, Chip, Empty, List, Scroll, ListRow, PageHeader, SearchField, Spinner, fmtDay, useLoad } from '../kit'
import { READS } from '../live'
import { certHref } from '../router'

/*
 * Certificates are files provisioning puts on the agent (Certimate writes
 * them, a mount brings them): config.yaml names them, and this only shows
 * them. Sites pick one by name.
 */

export function Expiry({ c }: { c: Cert }) {
  if (c.error) return null
  const total = 90
  const pct = Math.max(0, Math.min(100, (c.days_left / total) * 100))
  const bar = c.expired ? 'bg-error' : c.soon ? 'bg-warning' : 'bg-success'
  return (
    <div>
      <div className="mb-1.5 flex items-baseline justify-between text-sm">
        <span>{c.expired ? 'Expired' : `${c.days_left} days left`}</span>
        <span className="text-on-surface-variant">{fmtDay(c.not_after)}</span>
      </div>
      <div className="h-1 overflow-hidden rounded-full bg-surface-highest">
        <div className={`h-full rounded-full ${bar}`} style={{ width: `${pct}%` }} />
      </div>
    </div>
  )
}

export function Files({ c }: { c: { cert: string; key: string } }) {
  return (
    <div className="grid gap-1 text-xs text-on-surface-variant">
      <span className="flex items-center gap-1.5 break-all">
        <Icon name="file" className="size-4" />
        <span className="font-mono">{c.cert}</span>
      </span>
      <span className="flex items-center gap-1.5 break-all">
        <Icon name="key" className="size-4" />
        <span className="font-mono">{c.key}</span>
      </span>
    </div>
  )
}

export function Certificates() {
  const { data, error, loading } = useLoad(() => api.certificates(), [], READS.certificates)
  const [q, setQ] = useState('')
  const rows = useMemo(() => {
    const needle = q.trim().toLowerCase()
    return (data ?? []).filter((c) => needle === '' || c.name.toLowerCase().includes(needle) || c.names.some((n) => n.includes(needle)))
  }, [data, q])
  return (
    <>
      <PageHeader
        title="All certificates"
        subtitle="Files Certimate writes and config.yaml names: ozone serves them and reloads them when they change. Sites pick one by name."
      />
      {error && <Banner tone="error" className="mb-6">{error}</Banner>}
      {loading && !data && <Spinner />}
      {data && (
        <>
          <div className="mb-4 flex flex-wrap items-center gap-3">
            <SearchField value={q} onChange={setQ} placeholder="Search names" />
          </div>
          {rows.length === 0 ? (
            <Empty>
              {data.length === 0
                ? 'No certificates in config.yaml: sites are served over plain HTTP until one is declared there.'
                : 'No certificate matches.'}
            </Empty>
          ) : (
            <Scroll>
            <List>
              {rows.map((c) => (
                <ListRow
                  key={c.name}
                  icon={c.error || c.expired ? 'fail' : 'cert'}
                  tone={c.error || c.expired ? 'bad' : c.soon ? 'warn' : 'primary'}
                  title={c.name}
                  to={certHref(c.name)}
                  sub={c.error ? <span className="text-error">Unreadable: {c.error}</span> : <span className="break-words">{c.names.join(', ')}</span>}
                  chips={
                    <>
                      {!c.error &&
                        (c.expired ? (
                          <Chip tone="bad">expired {fmtDay(c.not_after)}</Chip>
                        ) : (
                          <Chip tone={c.soon ? 'warn' : 'ok'}>
                            {c.days_left} days · until {fmtDay(c.not_after)}
                          </Chip>
                        ))}
                      <Chip icon="globe">{c.used_by.length === 0 ? 'no site' : `${c.used_by.length} site${c.used_by.length === 1 ? '' : 's'}`}</Chip>
                    </>
                  }
                />
              ))}
            </List>
            </Scroll>
          )}
        </>
      )}
    </>
  )
}
