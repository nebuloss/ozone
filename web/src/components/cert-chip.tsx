import { type Site } from '../api'
import { Chip, fmtDay } from '../kit'

/** How a site is served: plain HTTP, or HTTPS with its certificate and until when, or what is wrong with it. */
export function CertChip({ site }: { site: Site }) {
  if (!site.https) return <Chip icon="lockOpen">HTTP only</Chip>
  const c = site.cert
  if (!c) return <Chip tone="bad" icon="fail">certificate {site.certificate} missing</Chip>
  if (c.error) return <Chip tone="bad" icon="fail">{c.name}: unreadable</Chip>
  if (c.expired) return <Chip tone="bad" icon="cert">{c.name} · expired {fmtDay(c.not_after)}</Chip>
  if (c.soon) return <Chip tone="warn" icon="cert">{c.name} · until {fmtDay(c.not_after)}</Chip>
  return (
    <Chip tone="ok" icon="lock">
      HTTPS · {c.name} · until {fmtDay(c.not_after)}
    </Chip>
  )
}
