import { ref, computed, watch } from 'vue'
import { defineStore } from 'pinia'
import { api, ApiError } from '@/lib/api'
import { useSrvlogStream } from '@/composables/useSrvlogStream'
import { useNetlogStream } from '@/composables/useNetlogStream'
import { useAppLogStream } from '@/composables/useAppLogStream'
import type { SrvlogSummary, AppLogSummary, VolumeBucket } from '@/types/stats'
import type { SrvlogEvent } from '@/types/srvlog'
import type { NetlogEvent } from '@/types/netlog'
import type { AppLogEvent } from '@/types/applog'

const SUMMARY_REFRESH_INTERVAL = 30_000 // 30 seconds
// A heatmap cell is half an hour, and each refresh counts seven days of rows.
const HEATMAP_REFRESH_INTERVAL = 5 * 60_000
const RECONNECT_INTERVAL = 5_000 // 5 seconds when disconnected
const MAX_RECENT_EVENTS = 10
const HIGH_SEVERITY_MAX = 2 // srvlog: crit and above
const HIGH_APPLOG_LEVELS = new Set(['FATAL', 'ERROR', 'WARN'])

// Map range labels to milliseconds for computing `from` timestamps.
const rangeDurations: Record<string, number> = {
  '1h': 1 * 3600_000,
  '6h': 6 * 3600_000,
  '12h': 12 * 3600_000,
  '24h': 24 * 3600_000,
  '7d': 7 * 24 * 3600_000,
  '30d': 30 * 24 * 3600_000,
}

function rangeToFrom(range: string): string {
  const ms = rangeDurations[range] ?? 24 * 3600_000
  return new Date(Date.now() - ms).toISOString()
}

/** Convert VolumeBucket[] → Record<"YYYY-MM-DD HH:mm", number> for heatmap. */
function volumeToHeatmap(buckets: VolumeBucket[]): Record<string, number> {
  const map: Record<string, number> = {}
  for (const b of buckets) {
    const d = new Date(b.time)
    const key = `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
    map[key] = b.total
  }
  return map
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

export const useHomeStore = defineStore('home', () => {
  const srvlogSummary = ref<SrvlogSummary | null>(null)
  const netlogSummary = ref<SrvlogSummary | null>(null)
  const applogSummary = ref<AppLogSummary | null>(null)
  const recentSrvlogEvents = ref<SrvlogEvent[]>([])
  const recentNetlogEvents = ref<NetlogEvent[]>([])
  const recentApplogEvents = ref<AppLogEvent[]>([])

  // Cross-feed shaping: merge the srvlog + netlog recent feeds into one
  // newest-first list tagged with a feed badge + detail route, capped at
  // MAX_RECENT_EVENTS. Lives in the store (not the view) so the shaping is
  // testable and reusable.
  const combinedRecentEvents = computed(() => {
    const s = recentSrvlogEvents.value.map((e) => ({
      ...e,
      _feed: 'srvlog' as const,
      _routeName: 'srvlog-detail',
    }))
    const n = recentNetlogEvents.value.map((e) => ({
      ...e,
      _feed: 'netlog' as const,
      _routeName: 'netlog-detail',
    }))
    return [...s, ...n]
      .sort((a, b) => new Date(b.received_at).getTime() - new Date(a.received_at).getTime())
      .slice(0, MAX_RECENT_EVENTS)
  })
  const srvlogHeatmap = ref<Record<string, number>>({})
  const netlogHeatmap = ref<Record<string, number>>({})
  const applogHeatmap = ref<Record<string, number>>({})

  // ── Cross-feed shaping: combined srvlog+netlog "syslog" getters ──
  // Same rationale as combinedRecentEvents: derivation lives in the store so
  // it is testable and reusable, not re-authored in views.

  // Syslog: combined total & trend
  const syslogTotal = computed(
    () => (srvlogSummary.value?.total ?? 0) + (netlogSummary.value?.total ?? 0),
  )

  const syslogTrend = computed(() => {
    const curr = syslogTotal.value
    const prev =
      (srvlogSummary.value?.previous_total ?? 0) + (netlogSummary.value?.previous_total ?? 0)
    if (prev === 0) return curr > 0 ? 100 : 0
    return ((curr - prev) / prev) * 100
  })

  // Syslog: combined severity breakdown for SeverityDistribution component
  const syslogSeverityBreakdown = computed(() => {
    const srvlog = srvlogSummary.value?.severity_breakdown ?? []
    const netlog = netlogSummary.value?.severity_breakdown ?? []
    const total = syslogTotal.value
    const map = new Map<number, { severity: number; label: string; count: number }>()
    for (const s of [...srvlog, ...netlog]) {
      const existing = map.get(s.severity)
      if (existing) {
        existing.count += s.count
      } else {
        map.set(s.severity, { severity: s.severity, label: s.label, count: s.count })
      }
    }
    return [...map.values()]
      .map((s) => ({ ...s, pct: total > 0 ? (s.count / total) * 100 : 0 }))
      .sort((a, b) => a.severity - b.severity)
  })

  // Syslog: merged top hosts from both feeds
  const syslogTopHosts = computed(() => {
    const srvlog = srvlogSummary.value?.top_hosts ?? []
    const netlog = netlogSummary.value?.top_hosts ?? []
    const total = syslogTotal.value
    const srvlogNames = new Set(srvlog.map((h) => h.name))
    const map = new Map<string, number>()
    for (const h of [...srvlog, ...netlog]) {
      map.set(h.name, (map.get(h.name) ?? 0) + h.count)
    }
    return [...map.entries()]
      .map(([name, count]) => ({
        name,
        count,
        pct: total > 0 ? (count / total) * 100 : 0,
        feed: srvlogNames.has(name) ? 'srvlog' : ('netlog' as 'srvlog' | 'netlog'),
      }))
      .sort((a, b) => b.count - a.count)
  })

  // Syslog: combined heatmap
  const syslogHeatmap = computed(() => {
    const combined: Record<string, number> = {}
    for (const [key, val] of Object.entries(srvlogHeatmap.value)) {
      combined[key] = (combined[key] ?? 0) + val
    }
    for (const [key, val] of Object.entries(netlogHeatmap.value)) {
      combined[key] = (combined[key] ?? 0) + val
    }
    return combined
  })
  const loading = ref(false)
  const loaded = ref(false)
  const error = ref<string | null>(null)
  const lastUpdated = ref<Date | null>(null)
  const range_ = ref(localStorage.getItem('home-range') ?? '24h')

  // The recent event lists may be missing events: their last load failed.
  const recentFailed = ref(false)

  let refreshTimer: ReturnType<typeof setTimeout> | undefined
  let pollId = 0
  let offline = false
  let heatmapsAt = 0
  let fetchVersion = 0
  let stopGapWatch: (() => void) | null = null
  let unsubSrvlog: (() => void) | null = null
  let unsubNetlog: (() => void) | null = null
  let unsubApplog: (() => void) | null = null
  const srvlogSeenIds = new Set<number>()
  const netlogSeenIds = new Set<number>()
  const applogSeenIds = new Set<number>()

  // Cap each dedup Set so a long-lived dashboard tab doesn't accumulate one id
  // per high-severity event forever. The displayed window is tiny
  // (MAX_RECENT_EVENTS); a few hundred remembered ids is far more than enough to
  // dedup SSE re-delivery (incl. the ~100-event reconnect backfill) while staying
  // bounded. Batch-evicts the oldest insertions, mirroring event-store-factory.
  const SEEN_IDS_HIGH = 600
  const SEEN_IDS_TRIM = 200
  function rememberSeen(seen: Set<number>, id: number) {
    seen.add(id)
    if (seen.size > SEEN_IDS_HIGH) {
      const iter = seen.values()
      for (let i = 0; i < SEEN_IDS_TRIM; i++) seen.delete(iter.next().value!)
    }
  }

  // ── SSE handlers: prepend matching live events ──

  function onSrvlogEvent(event: SrvlogEvent) {
    if (event.severity > HIGH_SEVERITY_MAX) return
    if (srvlogSeenIds.has(event.id)) return
    rememberSeen(srvlogSeenIds, event.id)
    recentSrvlogEvents.value = [event, ...recentSrvlogEvents.value].slice(0, MAX_RECENT_EVENTS)
  }

  function onNetlogEvent(event: NetlogEvent) {
    if (event.severity > HIGH_SEVERITY_MAX) return
    if (netlogSeenIds.has(event.id)) return
    rememberSeen(netlogSeenIds, event.id)
    recentNetlogEvents.value = [event, ...recentNetlogEvents.value].slice(0, MAX_RECENT_EVENTS)
  }

  function onApplogEvent(event: AppLogEvent) {
    if (!HIGH_APPLOG_LEVELS.has(event.level)) return
    if (applogSeenIds.has(event.id)) return
    rememberSeen(applogSeenIds, event.id)
    recentApplogEvents.value = [event, ...recentApplogEvents.value].slice(0, MAX_RECENT_EVENTS)
  }

  // ── Fetchers ──

  async function fetchSummaries(id: number) {
    if (!loaded.value) {
      loading.value = true
    }

    // Fetch independently so one failure doesn't block the others.
    const [srvlog, netlog, applog] = await Promise.allSettled([
      api.getSrvlogSummary(range_.value),
      api.getNetlogSummary(range_.value),
      api.getAppLogSummary(range_.value),
    ])
    if (id !== pollId) return // a newer poll, maybe for another range, has started
    if (srvlog.status === 'fulfilled') srvlogSummary.value = srvlog.value.data
    if (netlog.status === 'fulfilled') netlogSummary.value = netlog.value.data
    if (applog.status === 'fulfilled') applogSummary.value = applog.value.data

    // Detect connection-level failures: network errors or gateway errors (502-504).
    const isConnectionErr = (e: unknown) =>
      !(e instanceof ApiError) || (e.status >= 502 && e.status <= 504)
    const errMsg = (e: unknown) => (e instanceof Error && e.message ? e.message : 'unknown error')

    // Collect all errors from the feeds.
    const feedErrors: { name: string; err: unknown }[] = []
    if (srvlog.status === 'rejected') feedErrors.push({ name: 'srvlog', err: srvlog.reason })
    if (netlog.status === 'rejected') feedErrors.push({ name: 'netlog', err: netlog.reason })
    if (applog.status === 'rejected') feedErrors.push({ name: 'applog', err: applog.reason })

    const allFailed = feedErrors.length === 3
    const allConnection = feedErrors.every((f) => isConnectionErr(f.err))

    if (allFailed && allConnection) {
      error.value = 'connection'
    } else if (feedErrors.length > 0) {
      error.value = feedErrors.map((f) => `${f.name}: ${errMsg(f.err)}`).join('; ')
    } else {
      error.value = null
    }

    loading.value = false
    loaded.value = true
  }

  async function fetchRecentEvents() {
    const version = ++fetchVersion
    const from = rangeToFrom(range_.value)
    let failed = false

    try {
      const srvlogEventsRes = await api.getSrvlogs(
        new URLSearchParams({
          severity_max: String(HIGH_SEVERITY_MAX),
          limit: String(MAX_RECENT_EVENTS),
          from,
        }),
      )
      if (version !== fetchVersion) return
      const events = (srvlogEventsRes.data ?? []).slice(-MAX_RECENT_EVENTS)
      recentSrvlogEvents.value = events
      srvlogSeenIds.clear()
      for (const e of events) srvlogSeenIds.add(e.id)
    } catch {
      failed = true // keep existing data
    }

    try {
      const netlogEventsRes = await api.getNetlogs(
        new URLSearchParams({
          severity_max: String(HIGH_SEVERITY_MAX),
          limit: String(MAX_RECENT_EVENTS),
          from,
        }),
      )
      if (version !== fetchVersion) return
      const events = (netlogEventsRes.data ?? []).slice(-MAX_RECENT_EVENTS)
      recentNetlogEvents.value = events
      netlogSeenIds.clear()
      for (const e of events) netlogSeenIds.add(e.id)
    } catch {
      failed = true // keep existing data
    }

    try {
      const applogEventsRes = await api.getAppLogs(
        new URLSearchParams({ level: 'WARN', limit: String(MAX_RECENT_EVENTS), from }),
      )
      if (version !== fetchVersion) return
      const events = (applogEventsRes.data ?? []).slice(-MAX_RECENT_EVENTS)
      recentApplogEvents.value = events
      applogSeenIds.clear()
      for (const e of events) applogSeenIds.add(e.id)
    } catch {
      failed = true // keep existing data
    }

    if (version === fetchVersion) {
      recentFailed.value = failed
      lastUpdated.value = new Date()
    }
  }

  async function fetchHeatmaps() {
    heatmapsAt = Date.now()
    // The heatmap reads only each bucket's total, so skip the per-host breakdown.
    const params = new URLSearchParams({ interval: '30m', range: '7d', totals_only: 'true' })

    try {
      const res = await api.getSrvlogVolume(params)
      srvlogHeatmap.value = volumeToHeatmap(res.data ?? [])
    } catch {
      // Non-critical — keep existing data
    }

    try {
      const res = await api.getNetlogVolume(params)
      netlogHeatmap.value = volumeToHeatmap(res.data ?? [])
    } catch {
      // Non-critical — keep existing data
    }

    try {
      const res = await api.getAppLogVolume(params)
      applogHeatmap.value = volumeToHeatmap(res.data ?? [])
    } catch {
      // Non-critical — keep existing data
    }
  }

  /**
   * Refresh the summaries now and then again after a pause, sooner while the
   * server is away. One chain runs at a time: a new call replaces the last.
   */
  async function poll() {
    const id = ++pollId
    clearTimeout(refreshTimer)
    await fetchSummaries(id)
    if (id !== pollId) return
    const wasOffline = offline
    offline = error.value === 'connection'
    if (offline) {
      unsubscribeStreams()
    } else if (wasOffline) {
      subscribeStreams()
      fetchRecentEvents()
      fetchHeatmaps()
    } else if (Date.now() - heatmapsAt >= HEATMAP_REFRESH_INTERVAL) {
      fetchHeatmaps()
    }
    refreshTimer = setTimeout(poll, offline ? RECONNECT_INTERVAL : SUMMARY_REFRESH_INTERVAL)
  }

  function subscribeStreams() {
    const srvlog = useSrvlogStream()
    unsubSrvlog = srvlog.subscribe(onSrvlogEvent)
    const netlog = useNetlogStream()
    unsubNetlog = netlog.subscribe(onNetlogEvent)
    const applog = useAppLogStream()
    unsubApplog = applog.subscribe(onApplogEvent)
    // The resumed streams do not replay every event missed in a long gap.
    stopGapWatch = watch(
      [srvlog.reconnectAfterGap, netlog.reconnectAfterGap, applog.reconnectAfterGap],
      fetchRecentEvents,
    )
  }

  function unsubscribeStreams() {
    unsubSrvlog?.()
    unsubNetlog?.()
    unsubApplog?.()
    stopGapWatch?.()
    unsubSrvlog = null
    unsubNetlog = null
    unsubApplog = null
    stopGapWatch = null
  }

  function startRefresh() {
    stopRefresh()
    offline = false
    subscribeStreams()
    poll()
    fetchRecentEvents()
    fetchHeatmaps()
  }

  function setRange(r: string) {
    range_.value = r
    localStorage.setItem('home-range', r)
    recentSrvlogEvents.value = []
    recentNetlogEvents.value = []
    recentApplogEvents.value = []
    srvlogSeenIds.clear()
    netlogSeenIds.clear()
    applogSeenIds.clear()
    poll()
    fetchRecentEvents()
  }

  function stopRefresh() {
    pollId++ // a poll still waiting for its reply must not schedule the next
    clearTimeout(refreshTimer)
    unsubscribeStreams()
  }

  /** Drop buffered event rows so the next session starts clean. Called on logout. */
  function reset() {
    // Invalidate any in-flight fetchRecentEvents so it can't repopulate.
    fetchVersion++
    recentSrvlogEvents.value = []
    recentNetlogEvents.value = []
    recentApplogEvents.value = []
    srvlogSeenIds.clear()
    netlogSeenIds.clear()
    applogSeenIds.clear()
  }

  return {
    srvlogSummary,
    netlogSummary,
    applogSummary,
    recentSrvlogEvents,
    recentNetlogEvents,
    recentApplogEvents,
    recentFailed,
    combinedRecentEvents,
    syslogTotal,
    syslogTrend,
    syslogSeverityBreakdown,
    syslogTopHosts,
    syslogHeatmap,
    srvlogHeatmap,
    netlogHeatmap,
    applogHeatmap,
    loading,
    loaded,
    error,
    lastUpdated,
    range: range_,
    startRefresh,
    stopRefresh,
    setRange,
    reset,
  }
})
