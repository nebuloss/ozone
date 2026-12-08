import { api } from '../../api'
import { useLoad } from '../../kit'
import { READS } from '../../live'

/** The whole of the DNS: settings, the sites' names, the record groups and the servers, kept current. */
export function useDNS() {
  return useLoad('dns', () => api.dns(), [], READS.dns)
}

export type DNSData = ReturnType<typeof useDNS>['data']
