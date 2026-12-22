import { ref, computed } from 'vue'
import { defineStore } from 'pinia'
import { api } from '@/lib/api'
import { useRangeLoad } from '@/composables/useRangeLoad'
import type { RsyslogStatsSummary, RsyslogStatsTimeSeries } from '@/types/rsyslog-stats'
import type { SimplePoint } from '@/types/chart'

export const useRsyslogStatsStore = defineStore('rsyslog-stats', () => {
  const summary = ref<RsyslogStatsSummary | null>(null)
  const submittedSeries = ref<RsyslogStatsTimeSeries[]>([])
  const processedSeries = ref<RsyslogStatsTimeSeries[]>([])
  const queueSeries = ref<RsyslogStatsTimeSeries[]>([])

  /** Aggregate time-series across all components into simple totals per bucket. */
  function toSimpleLine(series: RsyslogStatsTimeSeries[]): SimplePoint[] {
    const bucketMap = new Map<string, number>()
    for (const point of series) {
      bucketMap.set(point.time, (bucketMap.get(point.time) ?? 0) + point.value)
    }
    return [...bucketMap.entries()]
      .map(([time, val]) => ({ x: new Date(time).getTime(), y: val }))
      .sort((a, b) => a.x - b.x)
  }

  const submittedLine = computed(() => toSimpleLine(submittedSeries.value))
  const processedLine = computed(() => toSimpleLine(processedSeries.value))
  const queueLine = computed(() => toSimpleLine(queueSeries.value))

  const volume = (params: URLSearchParams, field: string) =>
    api.getRsyslogStatsVolume(new URLSearchParams([...params, ['field', field]]))

  const { range, interval, loading, error, setPreset } = useRangeLoad(
    (params) =>
      Promise.all([
        api.getRsyslogStatsSummary(params.get('range')!),
        volume(params, 'submitted'),
        volume(params, 'processed'),
        volume(params, 'size'),
      ]),
    ([summaryRes, submittedRes, processedRes, queueRes]) => {
      summary.value = summaryRes.data
      submittedSeries.value = submittedRes.data
      processedSeries.value = processedRes.data
      queueSeries.value = queueRes.data
    },
    'failed to load rsyslog stats',
  )

  return {
    summary,
    submittedLine,
    processedLine,
    queueLine,
    loading,
    error,
    range,
    interval,
    setPreset,
  }
})
