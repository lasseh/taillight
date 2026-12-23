<script setup lang="ts">
import { ref, computed, watch, onUnmounted, onErrorCaptured } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useMetaStore } from '@/stores/meta'
import { useSrvlogFilterStore } from '@/stores/srvlog-filters'
import { useNetlogFilterStore } from '@/stores/netlog-filters'
import { useAppLogFilterStore } from '@/stores/applog-filters'
import { useAppLogMetaStore } from '@/stores/applog-meta'
import { useNetlogMetaStore } from '@/stores/netlog-meta'
import { useScrollStore } from '@/stores/scroll'
import { useSrvlogEventStore } from '@/stores/srvlog-events'
import { useNetlogEventStore } from '@/stores/netlog-events'
import { useAppLogEventStore } from '@/stores/applog-events'
import { useHomeStore } from '@/stores/home'
import { useSrvlogStream } from '@/composables/useSrvlogStream'
import { useNetlogStream } from '@/composables/useNetlogStream'
import { useAppLogStream } from '@/composables/useAppLogStream'
import { useNotifications } from '@/composables/useNotifications'
import { useFavicon } from '@/composables/useFavicon'
import { useFullscreen } from '@/composables/useFullscreen'
import { useNavHotkeys } from '@/composables/useNavHotkeys'
import { useColumnVisibility } from '@/composables/useColumnVisibility'
import AppHeader from '@/components/AppHeader.vue'
import FilterBar from '@/components/FilterBar.vue'
import NetlogFilterBar from '@/components/NetlogFilterBar.vue'
import AppLogFilterBar from '@/components/AppLogFilterBar.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import ConnectionBanner from '@/components/ConnectionBanner.vue'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const meta = useMetaStore()
const filters = useSrvlogFilterStore()
const netlogFilters = useNetlogFilterStore()
const appLogFilters = useAppLogFilterStore()
const appLogMeta = useAppLogMetaStore()
const netlogMeta = useNetlogMetaStore()
const scrollStore = useScrollStore()
const srvlogEvents = useSrvlogEventStore()
const netlogEvents = useNetlogEventStore()
const applogEvents = useAppLogEventStore()
const home = useHomeStore()

// Wait for initial navigation to complete before rendering the layout.
// This prevents a race where auth resolves (triggering layout render)
// before the router confirms the route (leaving <router-view> empty).
const routerReady = ref(false)
router.isReady().then(() => {
  routerReady.value = true
})

const isLoginRoute = computed(() => route.name === 'login')
const isLogRoute = computed(
  () => route.name === 'netlog' || route.name === 'srvlog' || route.name === 'applog',
)
const showJumpToLatest = computed(() => {
  if (!isLogRoute.value) return false
  return !scrollStore.isPinned(String(route.name))
})

const newEventCount = computed(() => scrollStore.getNewEventCount(String(route.name)))

const srvlogStream = useSrvlogStream()
const netlogStream = useNetlogStream()
const applogStream = useAppLogStream()
const { notifySrvlog, notifyNetlog, notifyApplog } = useNotifications()

// On a feed only its own stream counts, and the combined page needs all three.
// Elsewhere any stream shows that the server is there.
const streams = { srvlog: srvlogStream, netlog: netlogStream, applog: applogStream }
const streamConnected = computed(() => {
  if (route.name === 'feeds')
    return Object.values(streams).every((stream) => stream.connected.value)
  const current = streams[route.name as keyof typeof streams]
  return current
    ? current.connected.value
    : Object.values(streams).some((stream) => stream.connected.value)
})

// Every stream ends and reconnects about every five minutes, so the badge
// waits before it reports an outage. ConnectionBanner has its own delay.
const connected = ref(false)
let lostTimer: ReturnType<typeof setTimeout> | undefined
watch(
  streamConnected,
  (up) => {
    clearTimeout(lostTimer)
    if (up) connected.value = true
    else lostTimer = setTimeout(() => (connected.value = false), 5000)
  },
  { immediate: true },
)

const isHistoricalMode = computed(() => {
  if (route.name === 'netlog')
    return Boolean(netlogFilters.filters.from || netlogFilters.filters.to)
  if (route.name === 'srvlog') return Boolean(filters.filters.from || filters.filters.to)
  if (route.name === 'applog')
    return Boolean(appLogFilters.filters.from || appLogFilters.filters.to)
  return false
})

useFavicon(connected)
useNavHotkeys()

const { active: fullscreenActive, exit: exitFullscreen, toggle: toggleFullscreen } = useFullscreen()

// Program column toggle: only meaningful on routes that render a program column.
const programColumnRoute = computed(() => {
  if (route.name === 'srvlog') return 'srvlog'
  if (route.name === 'netlog') return 'netlog'
  return null
})
const srvlogProgramCol = useColumnVisibility('srvlog', 'program')
const netlogProgramCol = useColumnVisibility('netlog', 'program')
const programColumn = computed(() => {
  if (programColumnRoute.value === 'srvlog') return srvlogProgramCol
  if (programColumnRoute.value === 'netlog') return netlogProgramCol
  return null
})

// Muted toggle: only the syslog feeds hide muted events.
const mutedFeed = computed(() => {
  if (route.name === 'srvlog') return srvlogEvents
  if (route.name === 'netlog') return netlogEvents
  return null
})

// Clear button: wipe the current feed's buffer but keep filters and live tail.
function clearEvents() {
  if (route.name === 'srvlog') srvlogEvents.clear()
  else if (route.name === 'netlog') netlogEvents.clear()
  else if (route.name === 'applog') applogEvents.clear()
}

// Auto-exit fullscreen when navigating away from log routes.
watch(isLogRoute, (isLog) => {
  if (!isLog && fullscreenActive.value) {
    exitFullscreen()
  }
})

let unsubSrvlog: (() => void) | null = null
let unsubNetlog: (() => void) | null = null
let unsubApplog: (() => void) | null = null

function startStreams() {
  filters.initFromURL()
  netlogFilters.initFromURL()
  appLogFilters.initFromURL()
  meta.fetchAll()
  netlogMeta.fetchAll()
  appLogMeta.fetchAll()
  srvlogStream.start()
  netlogStream.start()
  applogStream.start()
  unsubSrvlog = srvlogStream.subscribe(notifySrvlog)
  unsubNetlog = netlogStream.subscribe(notifyNetlog)
  unsubApplog = applogStream.subscribe(notifyApplog)
}

function stopStreams() {
  unsubSrvlog?.()
  unsubNetlog?.()
  unsubApplog?.()
  unsubSrvlog = null
  unsubNetlog = null
  unsubApplog = null
  srvlogStream.stop()
  netlogStream.stop()
  applogStream.stop()
}

// Forget per-session data when the user logs out (or the session expires):
// stream backfill cursors and buffered event rows must not leak into the
// next login, which would otherwise backfill from a stale cursor and show
// prior-session rows.
function resetSessionState() {
  srvlogStream.reset()
  netlogStream.reset()
  applogStream.reset()
  srvlogEvents.reset()
  netlogEvents.reset()
  applogEvents.reset()
  home.reset()
}

// Start/stop streams based on auth state, but wait for router to be ready
// so that initFromURL() can read query params from the resolved route.
router.isReady().then(() => {
  watch(
    () => auth.user,
    (u) => {
      if (u) {
        startStreams()
      } else {
        stopStreams()
        resetSessionState()
      }
    },
    { immediate: true },
  )
})

onUnmounted(() => {
  stopStreams()
  clearTimeout(lostTimer)
})

// Global error boundary — catches uncaught errors from child components.
const fatalError = ref<string | null>(null)
onErrorCaptured((err) => {
  fatalError.value = err instanceof Error ? err.message : String(err)
  console.error('Uncaught component error:', err)
  return false
})
</script>

<template>
  <div
    v-if="fatalError"
    class="flex h-dvh items-center justify-center bg-neutral-900 text-neutral-200"
  >
    <div class="max-w-md space-y-4 text-center">
      <h1 class="text-xl font-semibold text-red-400">Something went wrong</h1>
      <p class="text-sm text-neutral-400">{{ fatalError }}</p>
      <button
        class="rounded bg-neutral-700 px-4 py-2 text-sm hover:bg-neutral-600"
        @click="fatalError = null"
      >
        Try again
      </button>
    </div>
  </div>
  <router-view v-else-if="isLoginRoute" />
  <div v-else-if="routerReady && auth.user" class="flex h-dvh flex-col">
    <template v-if="!fullscreenActive">
      <AppHeader />
      <NetlogFilterBar v-if="route.name === 'netlog'" />
      <FilterBar v-if="route.name === 'srvlog'" />
      <AppLogFilterBar v-if="route.name === 'applog'" />
    </template>
    <ConnectionBanner :connected="streamConnected" />
    <main class="flex min-h-0 flex-1 flex-col">
      <router-view v-slot="{ Component }">
        <KeepAlive include="NetlogListView,SrvlogListView,AppLogListView,AllFeedsView">
          <component :is="Component" />
        </KeepAlive>
      </router-view>
    </main>
    <div class="border-t-border bg-t-bg-dark relative flex items-center border-t px-4 py-1.5">
      <span
        v-if="isHistoricalMode"
        role="status"
        aria-label="Viewing historical data"
        class="bg-t-yellow/15 text-t-yellow inline-flex items-center gap-1.5 rounded px-1.5 py-0.5 text-xs"
      >
        <span class="bg-t-yellow inline-block h-1.5 w-1.5 rounded-full" aria-hidden="true" />
        historical
      </span>
      <StatusBadge v-else :connected="connected" />
      <button
        v-if="showJumpToLatest"
        class="text-t-magenta hover:text-t-fg absolute left-1/2 -translate-x-1/2 text-xs animate-subtle-pulse transition-colors"
        @click="scrollStore.triggerJump(String(route.name))"
      >
        <span class="hidden md:inline"
          >auto-scroll off{{ newEventCount > 0 ? ` · ${newEventCount} new` : '' }} — ↓ jump to
          latest (esc)</span
        >
        <span class="md:hidden">↓ latest{{ newEventCount > 0 ? ` (${newEventCount})` : '' }}</span>
      </button>
      <button
        v-if="isLogRoute"
        class="text-t-fg-dark hover:text-t-red ml-auto p-1 transition-colors"
        aria-label="Clear displayed events"
        title="Clear displayed events (filters kept)"
        @click="clearEvents()"
      >
        <!-- Circle-slash, devtools "clear console" metaphor -->
        <svg
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <circle cx="12" cy="12" r="9" />
          <line x1="5.6" y1="5.6" x2="18.4" y2="18.4" />
        </svg>
      </button>
      <button
        v-if="mutedFeed"
        class="text-t-fg-dark hover:text-t-fg flex items-center gap-1 p-1 transition-colors"
        aria-label="Show muted events"
        :aria-pressed="mutedFeed.showMuted"
        :title="
          mutedFeed.showMuted
            ? 'Hide muted events'
            : `Show muted events (${mutedFeed.hiddenMutedCount} live hidden since load)`
        "
        @click="mutedFeed.toggleMuted()"
      >
        <!-- Hiding (default) → eye-off -->
        <svg
          v-if="!mutedFeed.showMuted"
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <path
            d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19m-6.72-1.07a3 3 0 1 1-4.24-4.24"
          />
          <line x1="1" y1="1" x2="23" y2="23" />
        </svg>
        <!-- Showing → eye -->
        <svg
          v-else
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
          <circle cx="12" cy="12" r="3" />
        </svg>
        <span
          v-if="!mutedFeed.showMuted && mutedFeed.hiddenMutedCount > 0"
          class="text-[10px] leading-none tabular-nums"
          >{{ mutedFeed.hiddenMutedCount > 999 ? '999+' : mutedFeed.hiddenMutedCount }}</span
        >
      </button>
      <button
        v-if="programColumn"
        class="text-t-fg-dark hover:text-t-fg p-1 transition-colors"
        :aria-label="programColumn.visible.value ? 'Hide program column' : 'Show program column'"
        :title="programColumn.visible.value ? 'Hide program column' : 'Show program column'"
        @click="programColumn.toggle()"
      >
        <!-- Visible → inward chevrons ><  hint: click to collapse -->
        <svg
          v-if="programColumn.visible.value"
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <polyline points="5 6 9 12 5 18" />
          <polyline points="19 6 15 12 19 18" />
        </svg>
        <!-- Hidden → outward chevrons <>  hint: click to expand -->
        <svg
          v-else
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <polyline points="9 6 5 12 9 18" />
          <polyline points="15 6 19 12 15 18" />
        </svg>
      </button>
      <button
        v-if="isLogRoute"
        class="text-t-fg-dark hover:text-t-fg p-1 transition-colors"
        :aria-label="fullscreenActive ? 'Exit focus mode (f)' : 'Focus mode (f)'"
        :title="fullscreenActive ? 'Exit focus mode (f)' : 'Focus mode (f)'"
        @click="toggleFullscreen()"
      >
        <svg
          v-if="!fullscreenActive"
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <path d="M8 3H5a2 2 0 0 0-2 2v3" />
          <path d="M21 8V5a2 2 0 0 0-2-2h-3" />
          <path d="M3 16v3a2 2 0 0 0 2 2h3" />
          <path d="M16 21h3a2 2 0 0 0 2-2v-3" />
        </svg>
        <svg
          v-else
          class="h-3.5 w-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <path d="M4 14h6v6" />
          <path d="M20 10h-6V4" />
          <path d="M14 10l7-7" />
          <path d="M3 21l7-7" />
        </svg>
      </button>
    </div>
  </div>
</template>

<style>
@keyframes subtle-pulse {
  0%,
  100% {
    opacity: 1;
  }
  50% {
    opacity: 0.5;
  }
}
.animate-subtle-pulse {
  animation: subtle-pulse 3s ease-in-out infinite;
}
</style>
