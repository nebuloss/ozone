import { Banner, Chip, Empty, IconButton, List, ListRow, PageHeader, Scroll, SectionTitle, Spinner, TonalButton } from '../../kit'
import { dnsSearchHref } from '../../route'
import { siteHref } from '../../router'
import { useDNS } from './use-dns'

/**
 * /dns/sites: the built-in internal DNS. Every site's name is answered with
 * this agent's address; it follows the Sites list, and nothing of it is set
 * here.
 */
export function SitesDNSPage() {
  const { data, error: loadError, loading } = useDNS()

  if (loadError) return <Banner tone="error">{loadError}</Banner>
  if (loading && !data) return <Spinner />
  if (!data) return null
  const names = data.zones.flatMap((z) => z.names).sort((a, b) => a.name.localeCompare(b.name))

  return (
    <div className="flex min-h-0 max-w-[960px] flex-1 flex-col gap-6">
      <PageHeader
        title="Sites"
        subtitle="Built in: each site's name is answered with this agent's address. It follows the Sites list, and can't be edited here."
        actions={
          <TonalButton icon="add" to="/sites/new">
            Add a site
          </TonalButton>
        }
      />
      <section className="flex min-h-0 flex-1 flex-col">
        <SectionTitle aside={<Chip>{names.length}</Chip>}>Names</SectionTitle>
        {names.length === 0 ? (
          <Empty>No sites yet.</Empty>
        ) : (
          <Scroll>
          <List>
            {names.map((n) => (
              <ListRow
                key={n.name + n.type}
                icon="globe"
                tone="primary"
                title={n.name}
                to={siteHref(n.name)}
                sub={
                  <span className="font-mono text-[13px]">
                    {n.type} {n.value}
                  </span>
                }
                actions={<IconButton icon="search" label={`Look up ${n.name}`} to={dnsSearchHref(n.name)} />}
              />
            ))}
          </List>
          </Scroll>
        )}
      </section>
    </div>
  )
}
