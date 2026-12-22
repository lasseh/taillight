import { api } from '@/lib/api'
import { useSrvlogStream } from '@/composables/useSrvlogStream'
import { useSrvlogFilterStore } from '@/stores/srvlog-filters'
import { createEventStore } from '@/stores/event-store-factory'
import { matchesSyslogFilters } from '@/lib/live-filters'
import { useColumnVisibility } from '@/composables/useColumnVisibility'

export const useSrvlogEventStore = createEventStore({
  id: 'srvlog-events',
  routeName: 'srvlog',
  fetchEvents: (params, signal) => api.getSrvlogs(params, signal),
  useStream: useSrvlogStream,
  useFilterStore: useSrvlogFilterStore,
  matchesFilters: matchesSyslogFilters,
  // The only call site for this key: useColumnVisibility applies its default
  // on the first call, so a second caller could flip the default to show.
  showMuted: () => useColumnVisibility('srvlog', 'muted', false).visible,
})
