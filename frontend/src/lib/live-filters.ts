import type { AppLogEvent } from '@/types/applog'
import type { NetlogEvent } from '@/types/netlog'
import type { SrvlogEvent } from '@/types/srvlog'
import { LEVEL_RANK } from '@/lib/applog-constants'
import { wildcardMatch } from '@/lib/wildcard'

// The feeds share one unfiltered stream per type, so the browser applies the
// filter bar to live events itself. The rules must agree with the server's,
// which answers the history pages: Matches and the SQL filters in
// api/internal/model and api/internal/postgres.

type Filters = Record<string, string>

/** Substring match, ignoring case. */
function contains(text: string, search: string): boolean {
  return text.toLowerCase().includes(search.toLowerCase())
}

export function matchesSyslogFilters(event: SrvlogEvent | NetlogEvent, filters: Filters): boolean {
  if (filters.from || filters.to) return false
  if (filters.hostname && !wildcardMatchOrEqual(event.hostname, filters.hostname)) return false
  if (filters.programname && event.programname !== filters.programname) return false
  if (filters.syslogtag && event.syslogtag !== filters.syslogtag) return false
  if (filters.facility && event.facility !== Number(filters.facility)) return false
  if (filters.severity && event.severity !== Number(filters.severity)) return false
  if (filters.severity_max && event.severity > Number(filters.severity_max)) return false
  if (filters.search && !contains(event.message, filters.search)) return false
  return true
}

export function matchesAppLogFilters(event: AppLogEvent, filters: Filters): boolean {
  if (filters.from || filters.to) return false
  if (filters.service && event.service !== filters.service) return false
  if (filters.component && event.component !== filters.component) return false
  if (filters.host && !wildcardMatchOrEqual(event.host, filters.host)) return false
  if (filters.level_exact && event.level.toUpperCase() !== filters.level_exact.toUpperCase())
    return false
  // Level filter: include events at or above the selected level (lower rank = more severe).
  if (filters.level) {
    const filterRank = LEVEL_RANK[filters.level] ?? 99
    const eventRank = LEVEL_RANK[event.level] ?? 99
    if (eventRank > filterRank) return false
  }
  // shortcut: large attrs arrive cut to a preview, so a match past the cut
  // shows only after a reload; filter on the server if that is reported.
  if (
    filters.search &&
    !contains(event.msg, filters.search) &&
    !(event.attrs && contains(JSON.stringify(event.attrs), filters.search))
  )
    return false
  return true
}

// Without a `*` a host must match exactly, case included, as in SQL.
function wildcardMatchOrEqual(value: string, pattern: string): boolean {
  return pattern.includes('*') ? wildcardMatch(value, pattern) : value === pattern
}
