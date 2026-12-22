<script setup lang="ts">
import { ref, computed } from 'vue'
import { useDebounceFn } from '@/composables/useDebounceFn'
import { facilityLabels, severityOptions } from '@/lib/constants'
import FilterSelect from '@/components/FilterSelect.vue'
import HiddenFilters from '@/components/HiddenFilters.vue'
import DateRangePicker from '@/components/DateRangePicker.vue'
import { config } from '@/lib/config'

// Shared srvlog/netlog filter bar. The two feeds are identical except for the
// stores and route/path identifiers, which arrive as props from the thin
// per-feed wrappers (FilterBar, NetlogFilterBar).
interface SyslogFilterStore {
  filters: Record<
    'from' | 'to' | 'hostname' | 'programname' | 'facility' | 'severity_max' | 'search',
    string
  >
  activeFilters: Record<string, string>
  hasActiveFilters: boolean
  clearAll: () => void
}

const props = defineProps<{
  filterStore: SyslogFilterStore
  meta: {
    hosts: string[]
    programs: string[]
    facilities: number[]
    searchHosts: (q: string) => Promise<string[]>
    searchPrograms: (q: string) => Promise<string[]>
  }
  deviceRoute: string
  exportPath: string
  searchLabel: string
}>()

const filterStore = props.filterStore
const meta = props.meta

const mobileOpen = ref(false)
const activeFilterCount = computed(() => Object.keys(filterStore.activeFilters).length)

const hostOption = (h: string) => ({ value: h, label: h, colorClass: 'text-t-teal' })
const programOption = (p: string) => ({ value: p, label: p, colorClass: 'text-t-purple' })

const hostOptions = computed(() => meta.hosts.map(hostOption))
const programOptions = computed(() => meta.programs.map(programOption))

const fetchHostOptions = async (q: string) => (await meta.searchHosts(q)).map(hostOption)
const fetchProgramOptions = async (q: string) => (await meta.searchPrograms(q)).map(programOption)

const facilityOptions = computed(() =>
  meta.facilities.map((f) => ({
    value: String(f),
    label: facilityLabels[f] ?? String(f),
  })),
)

const searchInput = computed({
  get: () => filterStore.filters.search,
  set: useDebounceFn((val: string) => {
    filterStore.filters.search = val
  }, 300),
})

const canExport = computed(() => !!filterStore.filters.from && !!filterStore.filters.to)

function exportCSV() {
  const params = new URLSearchParams(filterStore.activeFilters)
  window.open(`${config.apiUrl}${props.exportPath}?${params}`, '_blank')
}
</script>

<template>
  <!-- Mobile trigger bar -->
  <div
    class="border-t-border bg-t-bg-dark flex items-center border-b px-4 py-1.5 md:hidden"
    @click="mobileOpen = !mobileOpen"
  >
    <div class="flex flex-1 items-center gap-2">
      <svg
        class="text-t-fg-dark h-3.5 w-3.5"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        stroke-width="2"
      >
        <path d="M22 3H2l8 9.46V19l4 2v-8.54L22 3z" />
      </svg>
      <span class="text-t-fg-dark text-xs">filters</span>
      <span v-if="activeFilterCount" class="bg-t-blue/20 text-t-blue rounded-full px-1.5 text-xs">{{
        activeFilterCount
      }}</span>
      <HiddenFilters
        :filters="filterStore.activeFilters"
        @remove="filterStore.filters[$event as keyof typeof filterStore.filters] = ''"
      />
    </div>
    <div class="flex items-center gap-3">
      <button
        v-if="filterStore.hasActiveFilters"
        class="text-t-red text-xs"
        aria-label="Clear all filters"
        @click.stop="filterStore.clearAll()"
      >
        clear
      </button>
      <RouterLink
        v-if="filterStore.filters.hostname && !filterStore.filters.hostname.includes('*')"
        :to="{ name: props.deviceRoute, params: { hostname: filterStore.filters.hostname } }"
        class="text-t-teal text-xs hover:underline"
        @click.stop
      >
        {{ filterStore.filters.hostname }} &rarr;
      </RouterLink>
      <button
        v-if="canExport"
        class="text-t-blue text-xs hover:underline"
        aria-label="Export filtered logs as CSV"
        @click.stop="exportCSV"
      >
        export csv
      </button>
    </div>
  </div>

  <!-- Mobile filter panel -->
  <Transition name="filter-panel">
    <div
      v-if="mobileOpen"
      class="border-t-border bg-t-bg-dark flex flex-col gap-3 border-b px-4 py-2 md:hidden"
    >
      <DateRangePicker
        :from="filterStore.filters.from"
        :to="filterStore.filters.to"
        @update:from="filterStore.filters.from = $event"
        @update:to="filterStore.filters.to = $event"
      />
      <FilterSelect
        v-model="filterStore.filters.severity_max"
        label="severity"
        :options="severityOptions"
      />
      <FilterSelect
        v-model="filterStore.filters.hostname"
        label="host"
        :options="hostOptions"
        :fetch-options="fetchHostOptions"
        searchable
      />
      <FilterSelect
        v-model="filterStore.filters.programname"
        label="program"
        :options="programOptions"
        :fetch-options="fetchProgramOptions"
        searchable
      />
      <FilterSelect
        v-model="filterStore.filters.facility"
        label="facility"
        :options="facilityOptions"
      />
      <label class="flex items-center gap-1">
        <span class="text-t-fg-dark text-xs">search</span>
        <input
          v-model="searchInput"
          type="text"
          placeholder="message…"
          :aria-label="props.searchLabel"
          class="bg-t-bg-dark border-t-border text-t-fg placeholder:text-t-fg-gutter hover:border-t-terminal focus:border-t-blue w-full border px-2 py-0.5 text-xs outline-none"
        />
      </label>
      <button
        class="bg-t-blue/15 text-t-blue w-full rounded py-1.5 text-xs active:bg-t-blue/25"
        @click="mobileOpen = false"
      >
        apply
      </button>
    </div>
  </Transition>

  <!-- Desktop filter bar -->
  <div
    class="border-t-border bg-t-bg-dark hidden flex-wrap items-center gap-3 border-b px-4 py-1.5 md:flex"
  >
    <DateRangePicker
      :from="filterStore.filters.from"
      :to="filterStore.filters.to"
      @update:from="filterStore.filters.from = $event"
      @update:to="filterStore.filters.to = $event"
    />
    <FilterSelect
      v-model="filterStore.filters.severity_max"
      label="severity"
      :options="severityOptions"
    />
    <FilterSelect
      v-model="filterStore.filters.hostname"
      label="host"
      :options="hostOptions"
      :fetch-options="fetchHostOptions"
      searchable
    />
    <FilterSelect
      v-model="filterStore.filters.programname"
      label="program"
      :options="programOptions"
      :fetch-options="fetchProgramOptions"
      searchable
    />
    <FilterSelect
      v-model="filterStore.filters.facility"
      label="facility"
      :options="facilityOptions"
    />
    <label class="flex items-center gap-1">
      <span class="text-t-fg-dark text-xs">search</span>
      <input
        v-model="searchInput"
        type="text"
        placeholder="message…"
        :aria-label="props.searchLabel"
        class="bg-t-bg-dark border-t-border text-t-fg placeholder:text-t-fg-gutter hover:border-t-terminal focus:border-t-blue w-64 border px-2 py-0.5 text-xs outline-none"
      />
    </label>

    <HiddenFilters
      :filters="filterStore.activeFilters"
      @remove="filterStore.filters[$event as keyof typeof filterStore.filters] = ''"
    />

    <button
      v-if="filterStore.hasActiveFilters"
      class="text-t-red text-xs"
      aria-label="Clear all filters"
      @click="filterStore.clearAll()"
    >
      clear
    </button>

    <span
      v-if="filterStore.filters.hostname && !filterStore.filters.hostname.includes('*')"
      class="text-t-fg-dark text-xs"
      >-</span
    >
    <RouterLink
      v-if="filterStore.filters.hostname && !filterStore.filters.hostname.includes('*')"
      :to="{ name: props.deviceRoute, params: { hostname: filterStore.filters.hostname } }"
      class="text-t-teal text-xs hover:underline"
    >
      {{ filterStore.filters.hostname }} details &rarr;
    </RouterLink>

    <button
      v-if="canExport"
      class="text-t-blue ml-auto text-xs hover:underline"
      aria-label="Export filtered logs as CSV"
      @click="exportCSV"
    >
      export csv
    </button>
  </div>
</template>

<style scoped>
.filter-panel-enter-active,
.filter-panel-leave-active {
  transition:
    opacity 0.15s ease,
    transform 0.15s ease;
  transform-origin: top;
}
.filter-panel-enter-from,
.filter-panel-leave-to {
  opacity: 0;
  transform: scaleY(0.95);
}
</style>
