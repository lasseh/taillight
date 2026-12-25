export interface VolumeBucket {
  time: string
  /** Every event in the bucket: the sum of by_host plus other. */
  total: number
  /** Top groups (hosts or services) over the range; the server caps how many. */
  by_host: Record<string, number>
  /** Events of the groups past the cap; 0 when none. */
  other: number
}

export interface VolumeResponse {
  data: VolumeBucket[]
}

/** Record for Unovis charts. Senders choose the group names, so the counts have
 * their own object, away from x (epoch ms) and total. */
export interface VolumeDataRecord {
  x: number
  total: number
  groups: Map<string, number>
}

export interface SeverityCount {
  severity: number
  label: string
  count: number
  pct: number
}

export interface LevelCount {
  level: string
  count: number
  pct: number
}

export interface TopSource {
  name: string
  count: number
  pct: number
}

export interface SrvlogSummary {
  total: number
  previous_total: number
  trend: number
  errors: number
  warnings: number
  severity_breakdown: SeverityCount[]
  top_hosts: TopSource[]
}

export interface AppLogSummary {
  total: number
  trend: number
  errors: number
  warnings: number
  level_breakdown: LevelCount[]
  top_services: TopSource[]
}

export interface SrvlogSummaryResponse {
  data: SrvlogSummary
}

export interface AppLogSummaryResponse {
  data: AppLogSummary
}
