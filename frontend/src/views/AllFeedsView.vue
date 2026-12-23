<script setup lang="ts">
import { computed, onActivated } from 'vue'
import { RouterLink } from 'vue-router'
import { useNetlogEventStore } from '@/stores/netlog-events'
import { useSrvlogEventStore } from '@/stores/srvlog-events'
import { useAppLogEventStore } from '@/stores/applog-events'
import { useNetlogFilterStore } from '@/stores/netlog-filters'
import { useSrvlogFilterStore } from '@/stores/srvlog-filters'
import { useAppLogFilterStore } from '@/stores/applog-filters'
import { useScrollStore } from '@/stores/scroll'
import { useColumnVisibility } from '@/composables/useColumnVisibility'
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
    shown: useColumnVisibility('feeds', 'netlog'),
  },
  {
    name: 'srvlog',
    badge: 'text-t-teal bg-t-teal/20 hover:bg-t-teal/30',
    table: SrvlogTable,
    events: useSrvlogEventStore(),
    filters: useSrvlogFilterStore(),
    shown: useColumnVisibility('feeds', 'srvlog'),
  },
  {
    name: 'applog',
    badge: 'text-t-magenta bg-t-magenta/20 hover:bg-t-magenta/30',
    table: AppLogTable,
    events: useAppLogEventStore(),
    filters: useAppLogFilterStore(),
    shown: useColumnVisibility('feeds', 'applog'),
  },
]

const shownFeeds = computed(() => feeds.filter((feed) => feed.shown.visible.value))

function resetLayout() {
  for (const feed of feeds) {
    const scrolledUp = feed.shown.visible.value && !scroll.isPinned(feed.name)
    feed.shown.show()
    // The panes change height, which leaves the newest rows below the edge.
    if (!scrolledUp) scroll.triggerJump(feed.name)
  }
}

onActivated(() => {
  for (const feed of feeds) {
    if (feed.events.events.length === 0) feed.events.enter()
  }
})
</script>

<template>
  <div class="bg-t-bg-dark flex min-h-0 flex-1 flex-col">
    <div
      v-if="shownFeeds.length === 0"
      class="text-t-fg-dark flex flex-1 flex-col items-center justify-center gap-2 text-sm"
    >
      <span>All feeds are removed.</span>
      <button class="text-t-teal hover:underline" @click="resetLayout()">Reset layout</button>
    </div>
    <!-- Removed feeds stay mounted: a table only wires up Escape and its scroll
         position when the whole page is activated. -->
    <section
      v-for="feed in feeds"
      v-show="feed.shown.visible.value"
      :key="feed.name"
      class="flex min-h-0 flex-1 flex-col"
    >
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
        <button
          v-if="feed === shownFeeds[0] && shownFeeds.length < feeds.length"
          class="text-t-teal text-xs font-normal normal-case tracking-normal hover:underline"
          @click="resetLayout()"
        >
          reset layout
        </button>
        <button
          class="text-t-fg-dark hover:text-t-red px-1 text-xl leading-none transition-colors"
          :aria-label="`Remove ${feed.name} from this page`"
          :title="`Remove ${feed.name} from this page`"
          @click="feed.shown.hide()"
        >
          &times;
        </button>
      </h2>
      <component :is="feed.table" />
    </section>
  </div>
</template>
