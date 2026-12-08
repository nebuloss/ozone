/* Checks a field's value before it goes in a list: '' when it is fine, else why not. */

/** An address or a CIDR, IPv4 or IPv6. */
export const isCIDR = (v: string) => {
  const m = /^([0-9a-fA-F:.]+)(?:\/(\d{1,3}))?$/.exec(v)
  if (!m) return 'Not an address or a CIDR, e.g. 192.168.1.0/24.'
  return ''
}

/** A domain name, a leading *. allowed. */
export const isName = (v: string) => (/^(\*\.)?[a-z0-9-]+(\.[a-z0-9-]+)+\.?$/i.test(v) ? '' : 'Not a domain name, e.g. insia.net.')
