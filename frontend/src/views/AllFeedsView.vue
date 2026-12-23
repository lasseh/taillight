<script setup lang="ts">
import { onActivated } from 'vue'
import { RouterLink } from 'vue-router'
import { useNetlogEventStore } from '@/stores/netlog-events'
import { useSrvlogEventStore } from '@/stores/srvlog-events'
import { useAppLogEventStore } from '@/stores/applog-events'
import { useNetlogFilterStore } from '@/stores/netlog-filters'
import { useSrvlogFilterStore } from '@/stores/srvlog-filters'
import { useAppLogFilterStore } from '@/stores/applog-filters'
import { useScrollStore } from '@/stores/scroll'
import NetlogTable from '@/components/NetlogTable.vue'
import SrvlogTable from '@/components/SrvlogTable.vue'
import AppLogTable from '@/components/AppLogTable.vue'

// Mock: all three feeds stacked on one page, for a vertical monitor.
defineOptions({ name: 'AllFeedsView' })

const scroll = useScrollStore()

const feeds = [
  {
    name: 'netlog',
    badge: 'text-t-fuchsia bg-t-fuchsia/20 hover:bg-t-fuchsia/30',
    table: NetlogTable,
    events: useNetlogEventStore(),
    filters: useNetlogFilterStore(),
  },
  {
    name: 'srvlog',
    badge: 'text-t-teal bg-t-teal/20 hover:bg-t-teal/30',
    table: SrvlogTable,
    events: useSrvlogEventStore(),
    filters: useSrvlogFilterStore(),
  },
  {
    name: 'applog',
    badge: 'text-t-magenta bg-t-magenta/20 hover:bg-t-magenta/30',
    table: AppLogTable,
    events: useAppLogEventStore(),
    filters: useAppLogFilterStore(),
  },
]

onActivated(() => {
  for (const feed of feeds) {
    if (feed.events.events.length === 0) feed.events.enter()
  }
})
</script>

<template>
  <div class="bg-t-bg-dark flex min-h-0 flex-1 flex-col">
    <section v-for="feed in feeds" :key="feed.name" class="flex min-h-0 flex-1 flex-col">
      <!-- Same divider as the dashboard sections: feed badge, then a line. -->
      <h2
        class="flex items-center gap-2 px-4 py-1.5 text-sm font-semibold uppercase tracking-wider"
      >
        <RouterLink
          :to="{ name: feed.name, query: feed.filters.activeFilters }"
          class="rounded px-2 py-0.5 transition-colors"
          :class="feed.badge"
          >{{ feed.name }}</RouterLink
        >
        <span class="bg-t-border h-px flex-1"></span>
        <span
          v-if="feed.filters.hasActiveFilters"
          class="text-t-fg-dark text-xs font-normal normal-case tracking-normal"
        >
          {{
            Object.entries(feed.filters.activeFilters)
              .map(([key, value]) => `${key} = ${value}`)
              .join(', ')
          }}
          <button
            class="text-t-red ml-1"
            :aria-label="`Clear ${feed.name} filters`"
            @click="feed.filters.clearAll()"
          >
            clear
          </button>
        </span>
        <button
          v-if="!scroll.isPinned(feed.name)"
          class="text-t-magenta hover:text-t-fg text-xs font-normal normal-case tracking-normal transition-colors"
          @click="scroll.triggerJump(feed.name)"
        >
          {{ scroll.getNewEventCount(feed.name) }} new &darr;
        </button>
      </h2>
      <component :is="feed.table" />
    </section>
  </div>
</template>
