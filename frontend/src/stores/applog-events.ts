import { api } from '@/lib/api'
import { useAppLogStream } from '@/composables/useAppLogStream'
import { useAppLogFilterStore } from '@/stores/applog-filters'
import { createEventStore } from '@/stores/event-store-factory'
import { matchesAppLogFilters } from '@/lib/live-filters'

export const useAppLogEventStore = createEventStore({
  id: 'applog-events',
  routeName: 'applog',
  fetchEvents: (params, signal) => api.getAppLogs(params, signal),
  useStream: useAppLogStream,
  useFilterStore: useAppLogFilterStore,
  matchesFilters: matchesAppLogFilters,
})
