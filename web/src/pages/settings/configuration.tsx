import { api, type ConfigView, type Origin, type Setting } from '../../api'
import { Icon } from '../../icons'
import { Banner, Card, Chip, PageHeader, Scroll, Spinner, useLoad } from '../../kit'
import { READS } from '../../live'
import { Link } from '../../router'

/*
 * The configuration, as claudication shows its own: one row per setting,
 * grouped, with where its value comes from: config.yaml for what
 * provisioning owns, the database for what these pages edit.
 */

function useConfig() {
  return useLoad<ConfigView>('config', () => api.config(), [], READS.config)
}

function OriginChip({ origin }: { origin: Origin }) {
  if (origin === 'file') return <Chip tone="ok">config.yaml</Chip>
  if (origin === 'database') return <Chip tone="accent">edited here</Chip>
  if (origin === 'running') return <Chip>running</Chip>
  return <Chip>default</Chip>
}

/** The ⓘ beside a key: what the setting does, on hover or focus. */
function About({ s }: { s: Setting }) {
  return (
    <span className="group relative inline-flex">
      <button
        type="button"
        aria-label={`About ${s.key}`}
        className="grid size-7 cursor-help place-items-center rounded-full border-0 bg-transparent p-0 text-on-surface-variant"
      >
        <Icon name="info" className="size-[18px]" />
      </button>
      <span
        role="tooltip"
        className="pointer-events-none invisible absolute top-full left-0 z-20 mt-1 w-[320px] rounded-[var(--radius-md3-m)] bg-surface-highest p-3 text-sm text-on-surface opacity-0 shadow-lg transition-opacity group-focus-within:visible group-focus-within:opacity-100 group-hover:visible group-hover:opacity-100"
      >
        {s.doc}
      </span>
    </span>
  )
}

/** /settings/configuration */
export function ConfigurationPage() {
  const { data, error, loading } = useConfig()
  const groups: { name: string; settings: Setting[] }[] = []
  for (const s of data?.settings ?? []) {
    let g = groups.find((x) => x.name === s.group)
    if (!g) groups.push((g = { name: s.group, settings: [] }))
    g.settings.push(s)
  }
  return (
    <>
      <PageHeader title="Configuration" subtitle="What the agent runs with, setting by setting, and where each value comes from." />
      {error && <Banner tone="error">{error}</Banner>}
      {loading && !data && <Spinner />}
      {data && (
        <Card className="flex min-h-0 flex-1 flex-col">
          <div className="mb-5 grid gap-3">
            <Banner>
              What provisioning owns (the agent's name and address, the certificates' files) is read from{' '}
              <code className="font-mono">{data.path}</code> and changed on the agent. Everything else is kept in{' '}
              <code className="font-mono">{data.database}</code> and edited from these pages: follow a value to its page.
            </Banner>
            {data.error && <Banner tone="error">The configuration doesn't load: {data.error}</Banner>}
          </div>
          <Scroll>
          <div className="grid gap-6">
            {groups.map((g) => (
              <section key={g.name}>
                <h3 className="mt-0 mb-2 text-sm font-medium text-on-surface">{g.name}</h3>
                <ul className="m-0 flex list-none flex-col gap-1.5 p-0">
                  {g.settings.map((s) => (
                    <li
                      key={s.key}
                      className="grid grid-cols-[minmax(0,1fr)_7.5rem] items-center gap-x-4 gap-y-1 rounded-[var(--radius-md3-l)] bg-surface-lowest px-4 py-2.5 sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)_7.5rem]"
                    >
                      <span className="flex min-w-0 items-center gap-1">
                        <code className="truncate font-mono text-sm font-medium text-on-surface" title={s.key}>
                          {s.key}
                        </code>
                        <About s={s} />
                      </span>
                      <span className="col-span-2 row-start-2 min-w-0 text-sm sm:col-span-1 sm:row-start-auto">
                        {s.value === '' ? (
                          <span className="text-on-surface-variant">unset</span>
                        ) : s.href ? (
                          <Link to={s.href} className="font-mono break-all">
                            {s.value}
                          </Link>
                        ) : (
                          <code className="font-mono break-all text-on-surface">{s.value}</code>
                        )}
                      </span>
                      <span className="justify-self-end">
                        <OriginChip origin={s.origin} />
                      </span>
                    </li>
                  ))}
                </ul>
              </section>
            ))}
          </div>
          </Scroll>
        </Card>
      )}
    </>
  )
}
