import { api } from '@/lib/api'
import { useNetlogStream } from '@/composables/useNetlogStream'
import { useNetlogFilterStore } from '@/stores/netlog-filters'
import { createEventStore } from '@/stores/event-store-factory'
import { matchesSyslogFilters } from '@/lib/live-filters'
import { useColumnVisibility } from '@/composables/useColumnVisibility'

export const useNetlogEventStore = createEventStore({
  id: 'netlog-events',
  routeName: 'netlog',
  fetchEvents: (params, signal) => api.getNetlogs(params, signal),
  useStream: useNetlogStream,
  useFilterStore: useNetlogFilterStore,
  matchesFilters: matchesSyslogFilters,
  // The only call site for this key: useColumnVisibility applies its default
  // on the first call, so a second caller could flip the default to show.
  showMuted: () => useColumnVisibility('netlog', 'muted', false).visible,
})
