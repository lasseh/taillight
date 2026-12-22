import { ref, computed } from 'vue'
import { defineStore } from 'pinia'
import { api } from '@/lib/api'
import { useRangeLoad } from '@/composables/useRangeLoad'
import type { TaillightMetricsSummary, TaillightMetricsTimeSeries } from '@/types/taillight-metrics'
import type { SimplePoint } from '@/types/chart'

export const useTaillightMetricsStore = defineStore('taillight-metrics', () => {
  const summary = ref<TaillightMetricsSummary | null>(null)
  const eventsBroadcastSeries = ref<TaillightMetricsTimeSeries[]>([])
  const netlogBroadcastSeries = ref<TaillightMetricsTimeSeries[]>([])
  const applogBroadcastSeries = ref<TaillightMetricsTimeSeries[]>([])
  const sseClientsSrvlogSeries = ref<TaillightMetricsTimeSeries[]>([])
  const sseClientsNetlogSeries = ref<TaillightMetricsTimeSeries[]>([])
  const sseClientsApplogSeries = ref<TaillightMetricsTimeSeries[]>([])
  const dbPoolActiveSeries = ref<TaillightMetricsTimeSeries[]>([])
  const dbPoolIdleSeries = ref<TaillightMetricsTimeSeries[]>([])
  const dbPoolTotalSeries = ref<TaillightMetricsTimeSeries[]>([])

  function toSimpleLine(series: TaillightMetricsTimeSeries[]): SimplePoint[] {
    return series
      .map((p) => ({ x: new Date(p.time).getTime(), y: p.value }))
      .sort((a, b) => a.x - b.x)
  }

  const eventsBroadcastLine = computed(() => toSimpleLine(eventsBroadcastSeries.value))
  const netlogBroadcastLine = computed(() => toSimpleLine(netlogBroadcastSeries.value))
  const applogBroadcastLine = computed(() => toSimpleLine(applogBroadcastSeries.value))
  const sseClientsSrvlogLine = computed(() => toSimpleLine(sseClientsSrvlogSeries.value))
  const sseClientsNetlogLine = computed(() => toSimpleLine(sseClientsNetlogSeries.value))
  const sseClientsApplogLine = computed(() => toSimpleLine(sseClientsApplogSeries.value))
  const dbPoolActiveLine = computed(() => toSimpleLine(dbPoolActiveSeries.value))
  const dbPoolIdleLine = computed(() => toSimpleLine(dbPoolIdleSeries.value))
  const dbPoolTotalLine = computed(() => toSimpleLine(dbPoolTotalSeries.value))

  const volume = (params: URLSearchParams, field: string) =>
    api.getTaillightMetricsVolume(new URLSearchParams([...params, ['field', field]]))

  const { range, interval, loading, error, setPreset } = useRangeLoad(
    (params) =>
      Promise.all([
        api.getTaillightMetricsSummary(params.get('range')!),
        volume(params, 'events_broadcast'),
        volume(params, 'netlog_events_broadcast'),
        volume(params, 'applog_events_broadcast'),
        volume(params, 'sse_clients_srvlog'),
        volume(params, 'sse_clients_netlog'),
        volume(params, 'sse_clients_applog'),
        volume(params, 'db_pool_active'),
        volume(params, 'db_pool_idle'),
        volume(params, 'db_pool_total'),
      ]),
    ([
      summaryRes,
      eventsBroadcastRes,
      netlogBroadcastRes,
      applogBroadcastRes,
      sseClientsSrvlogRes,
      sseClientsNetlogRes,
      sseClientsApplogRes,
      dbPoolActiveRes,
      dbPoolIdleRes,
      dbPoolTotalRes,
    ]) => {
      summary.value = summaryRes.data
      eventsBroadcastSeries.value = eventsBroadcastRes.data
      netlogBroadcastSeries.value = netlogBroadcastRes.data
      applogBroadcastSeries.value = applogBroadcastRes.data
      sseClientsSrvlogSeries.value = sseClientsSrvlogRes.data
      sseClientsNetlogSeries.value = sseClientsNetlogRes.data
      sseClientsApplogSeries.value = sseClientsApplogRes.data
      dbPoolActiveSeries.value = dbPoolActiveRes.data
      dbPoolIdleSeries.value = dbPoolIdleRes.data
      dbPoolTotalSeries.value = dbPoolTotalRes.data
    },
    'failed to load taillight metrics',
  )

  return {
    summary,
    eventsBroadcastLine,
    netlogBroadcastLine,
    applogBroadcastLine,
    sseClientsSrvlogLine,
    sseClientsNetlogLine,
    sseClientsApplogLine,
    dbPoolActiveLine,
    dbPoolIdleLine,
    dbPoolTotalLine,
    loading,
    error,
    range,
    interval,
    setPreset,
  }
})
