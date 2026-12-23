import { ref, shallowRef, computed, watch, onScopeDispose, type Ref } from 'vue'
import { defineStore } from 'pinia'
import { useRoute } from 'vue-router'
import { useScrollStore } from '@/stores/scroll'

// Buffer cap while pinned (live-tail mode). The browser holds ~MAX_EVENTS
// rows during normal operation, keeping the DOM cheap and scroll snappy.
const MAX_EVENTS = 2000

// Buffer cap while unpinned (deliberate scrollback / investigation mode).
// The buffer is allowed to grow beyond MAX_EVENTS so paging back preserves
// both the historical context AND the live tail accumulating below. Hitting
// this ceiling parks hasMore at false; the user can scroll up to read what's
// loaded but cannot fetch more older pages without first re-attaching to
// live (Esc / jump-to-latest / organic scroll-to-bottom), which trims the
// buffer back to MAX_EVENTS.
const MAX_EVENTS_DETACHED = 10_000

// Live SSE events allowed to append after detaching. Without this bound, a
// tab left scrolled-up passively accumulates events to MAX_EVENTS_DETACHED
// per feed — un-virtualized DOM rows made that multi-GB in long sessions.
// Beyond the limit, events are dropped and the jump-to-latest pill keeps
// counting; re-attaching refetches the latest page to close the gap. Counts
// appends (not buffer length) so paging back older events doesn't consume
// the live allowance.
const DETACHED_SSE_APPEND_LIMIT = 500

// The list API refuses a search without 'from', since an unbounded search can
// scan every retained row. A search the user gave no 'from' covers this much
// history before the 'to' bound (or now).
export const SEARCH_WINDOW_MS = 7 * 24 * 60 * 60 * 1000

/** What the store needs to know about an event. */
interface FeedEvent {
  id: number
  received_at: string
  muted_by?: number
}

/**
 * The list API's cursor for "older than this event": base64 of
 * "<unix nanoseconds>,<id>", as model.Cursor.Encode writes it. Built from the
 * text because a Date drops the microseconds.
 */
export function cursorBefore(event: FeedEvent): string {
  const [, fraction = ''] = /\.(\d+)/.exec(event.received_at) ?? []
  const seconds = Date.parse(event.received_at.replace(/\.\d+/, '')) / 1000
  return btoa(`${seconds}${fraction.padEnd(9, '0')},${event.id}`)
}

interface EventStoreConfig<TEvent extends FeedEvent> {
  /** Pinia store identifier. */
  id: string
  /** Route name to watch for filter changes. */
  routeName: string
  /** Fetch a page of events from the API. */
  fetchEvents: (
    params: URLSearchParams,
    signal?: AbortSignal,
  ) => Promise<{ data: TEvent[]; cursor?: string; has_more: boolean }>
  /** Get the SSE stream composable. */
  useStream: () => {
    connected: Ref<boolean>
    /** Bumped when the stream reconnects after an outage long enough to outrun the server's SSE backfill window. */
    reconnectAfterGap: Ref<number>
    subscribe: (cb: (event: TEvent) => void) => () => void
  }
  /** Get the filter store — must return an object with activeFilters (unwrapped by Pinia). */
  useFilterStore: () => { activeFilters: Record<string, string> }
  /** Client-side filter for SSE events. */
  matchesFilters: (event: TEvent, filters: Record<string, string>) => boolean
  /**
   * Get the persisted "show muted events" state. While it is false, live
   * events marked muted_by are dropped and counted. Omitted, the feed never
   * hides anything.
   */
  showMuted?: () => Ref<boolean>
}

/**
 * Creates a Pinia event store with SSE subscription, deduplication, and cursor-based pagination.
 */
export function createEventStore<TEvent extends FeedEvent>(config: EventStoreConfig<TEvent>) {
  return defineStore(config.id, () => {
    const route = useRoute()

    const events = shallowRef<TEvent[]>([])
    const loading = ref(false)
    const error = ref<string | null>(null)

    // History pagination.
    const cursor = ref<string | null>(null)
    const hasMore = ref(false)
    // True when the buffer is at MAX_EVENTS_DETACHED during scrollback and we
    // refuse to fetch more older pages. The user must re-attach to live to
    // reset. Distinct from hasMore=false-because-server-has-no-more.
    const atCap = ref(false)

    // SSE deduplication.
    const _knownIds = new Set<number>()
    const _initialLoadComplete = ref(false)

    // Live events that arrived while enter() was loading. Its query may have
    // read the table before they were stored, so they are handled after it.
    let _pending: TEvent[] = []

    // Detached live-tail bookkeeping (plain lets — nothing renders them).
    let _detachedAppends = 0
    let _droppedWhileDetached = false

    // 'from' sent with a search that has none (see SEARCH_WINDOW_MS). Fixed
    // from one reset to the next, so every page of a search shares a window.
    let _searchFrom: string | null = null

    const showMuted = config.showMuted?.() ?? ref(true)
    // Live SSE events dropped as muted since the last enter/clear/reset.
    // History rows excluded server-side are not counted.
    const hiddenMutedCount = ref(0)

    // Subscribe to the global SSE stream.
    const stream = config.useStream()

    const filterStore = config.useFilterStore()
    const scrollStore = useScrollStore()

    // The combined page shows every feed.
    const onScreen = () => route.name === config.routeName || route.name === 'feeds'

    // Wrap the Pinia-unwrapped activeFilters in a computed for reactivity.
    const activeFilters = computed(() => filterStore.activeFilters)

    // Keep the newest MAX_EVENTS rows. The trimmed ones can still be paged
    // back, so history continues from the oldest row kept, and a page already
    // on its way continues from the wrong one.
    function trimToLive(rows: TEvent[]) {
      if (rows.length > MAX_EVENTS) {
        rows = rows.slice(-MAX_EVENTS)
        _abortController?.abort()
        cursor.value = cursorBefore(rows[0]!)
        hasMore.value = true
        atCap.value = false
      }
      events.value = rows
    }

    function onLiveEvent(event: TEvent) {
      if (!_initialLoadComplete.value) {
        if (loading.value) {
          _pending.push(event)
          if (_pending.length > MAX_EVENTS) _pending.shift()
        }
        return
      }
      if (_knownIds.has(event.id)) return
      if (!config.matchesFilters(event, activeFilters.value)) return
      _knownIds.add(event.id)
      // Trim oldest 5k IDs when set exceeds 10k to prevent unbounded memory
      // growth during long-lived sessions.
      if (_knownIds.size > 10000) {
        const iter = _knownIds.values()
        for (let i = 0; i < 5000; i++) {
          _knownIds.delete(iter.next().value!)
        }
      }
      // After the dedup so a re-emitted muted event is counted once; before
      // the pinned branch so muted drops neither tick the "N new" pill nor
      // use up the detached append allowance.
      if (!showMuted.value && event.muted_by != null) {
        hiddenMutedCount.value++
        return
      }
      if (scrollStore.isPinned(config.routeName)) {
        // Live-tail: append with cap, oldest trimmed.
        _detachedAppends = 0
        trimToLive([...events.value, event])
      } else if (
        !atCap.value &&
        _detachedAppends < DETACHED_SSE_APPEND_LIMIT &&
        events.value.length < MAX_EVENTS_DETACHED
      ) {
        // Scrollback mode: append without trimming so the user keeps both
        // their historical context and the live tail accumulating below.
        _detachedAppends++
        events.value = [...events.value, event]
        if (events.value.length >= MAX_EVENTS_DETACHED) {
          atCap.value = true
          hasMore.value = false
        }
      } else {
        // Append limit or cap reached while unpinned: drop the event from
        // the buffer but keep the counter ticking so the user knows how many
        // they've missed. EventTable's watch on events.value can't see this
        // since we don't mutate, so increment directly. reattach() closes
        // the resulting gap with a refetch.
        _droppedWhileDetached = true
        scrollStore.addNewEvents(config.routeName, 1)
      }
    }
    const _unsubscribe = stream.subscribe(onLiveEvent)

    let _abortController: AbortController | null = null
    // Bumped by each load that passes the guards; a load whose number is no
    // longer current has been superseded and must not touch `loading`.
    let _loadSeq = 0

    /**
     * Fetch a page of history. A reset load (enter(): first load, filter or
     * show-muted change) supersedes one in flight, so the buffer always ends
     * up loaded for the current filters and mode; a page-back load waits.
     * Resolves to false when the load did not run or a newer one superseded it.
     */
    async function loadHistory(
      reset = false,
      wrapMerge?: (mutate: () => void) => void,
    ): Promise<boolean> {
      if (loading.value && !reset) return false
      if (!reset && !hasMore.value) return false

      if (_abortController) {
        _abortController.abort()
      }
      _abortController = new AbortController()
      const signal = _abortController.signal
      const seq = ++_loadSeq

      loading.value = true
      error.value = null

      if (reset) {
        events.value = []
        cursor.value = null
        atCap.value = false
        _knownIds.clear()
        _searchFrom = null
      }

      try {
        const params = new URLSearchParams(activeFilters.value)
        if (params.has('search') && !params.has('from')) {
          const to = params.get('to')
          _searchFrom ??= new Date(
            (to ? Date.parse(to) : Date.now()) - SEARCH_WINDOW_MS,
          ).toISOString()
          params.set('from', _searchFrom)
        }
        params.set('limit', '100')
        if (cursor.value) {
          params.set('cursor', cursor.value)
        }
        if (!showMuted.value) {
          params.set('hide_muted', 'true')
        }

        const res = await config.fetchEvents(params, signal)
        // Aborted by a newer load, clear() or reset(): a response already in
        // hand must not land.
        if (signal.aborted) return seq === _loadSeq
        // API returns events in DESC order; reverse to chronological for display.
        const reversed = [...res.data].reverse()

        for (const e of reversed) {
          _knownIds.add(e.id)
        }
        // Safety net: while hiding at response time, drop rows that still
        // came back marked (SQL ILIKE and the Go matcher can disagree on
        // non-ASCII case folding). Their ids stay known so SSE doesn't re-add
        // them, and they don't count as hidden.
        const page = showMuted.value ? reversed : reversed.filter((e) => e.muted_by == null)

        if (reset) {
          events.value = page
        } else {
          const shown = new Set(events.value.map((e) => e.id))
          const older = page.filter((e) => !shown.has(e.id))
          const merge = () => {
            // Scrollback mode: prepend without trimming. The buffer holds the
            // complete chronological window from the oldest paged-back event
            // through the live tail. Re-attach to live (reattach()) trims it
            // back to MAX_EVENTS.
            events.value = [...older, ...events.value]
          }
          // wrapMerge lets the caller preserve scroll position when prepending
          // older events (see EventTable.preserveScrollForPrepend).
          if (wrapMerge) {
            wrapMerge(merge)
          } else {
            merge()
          }
        }

        cursor.value = res.cursor ?? null
        // Park hasMore at false once the scrollback buffer reaches its
        // ceiling; the user must re-attach to live (which trims) before
        // fetching more older pages.
        if (events.value.length >= MAX_EVENTS_DETACHED) {
          atCap.value = true
          hasMore.value = false
        } else {
          hasMore.value = res.has_more
        }
      } catch (e) {
        if (signal.aborted) return seq === _loadSeq
        error.value = e instanceof Error ? e.message : 'failed to load events'
      } finally {
        // A newer load owns the flag until it settles.
        if (seq === _loadSeq) loading.value = false
      }
      return true
    }

    /**
     * Drop all buffered events and pagination state without refetching.
     * Called on logout so the next session starts clean.
     */
    function reset() {
      if (_abortController) {
        _abortController.abort()
        _abortController = null
      }
      // Supersede the in-flight load so its enter() doesn't mark the
      // initial load complete; it no longer clears `loading`, so do it here.
      _loadSeq++
      loading.value = false
      events.value = []
      cursor.value = null
      hasMore.value = false
      atCap.value = false
      _knownIds.clear()
      _pending = []
      _initialLoadComplete.value = false
      _detachedAppends = 0
      _droppedWhileDetached = false
      hiddenMutedCount.value = 0
      error.value = null
    }

    /** Called when the list view activates for the first time. */
    async function enter() {
      events.value = []
      cursor.value = null
      hasMore.value = false
      atCap.value = false
      _knownIds.clear()
      _pending = []
      _initialLoadComplete.value = false
      _detachedAppends = 0
      _droppedWhileDetached = false
      hiddenMutedCount.value = 0

      // A superseded enter leaves the flag to the enter that replaced it, so
      // live events wait for the load that will actually land.
      if (!(await loadHistory(true))) return
      _initialLoadComplete.value = true
      const pending = _pending
      _pending = []
      pending.forEach(onLiveEvent)
    }

    /**
     * Return to live-tail mode. Called on the rising edge of isPinned (Esc,
     * jump-to-latest, organic scroll-to-bottom). If live events were dropped
     * while detached (DETACHED_SSE_APPEND_LIMIT), the tail has a gap and the
     * buffer is refetched via enter(). Otherwise the scrollback buffer is
     * trimmed back to MAX_EVENTS; when it is no longer than that, history
     * continues from where it was.
     */
    function reattach() {
      _detachedAppends = 0
      if (_droppedWhileDetached) {
        // Live events were dropped while detached, so the buffered tail has
        // an invisible gap — trimming isn't enough, refetch the latest page.
        // enter() empties the buffer; EventTable's 0→N watch re-pins and
        // scrolls to bottom when the fresh page lands.
        _droppedWhileDetached = false
        void enter()
        return
      }
      trimToLive(events.value)
    }

    /**
     * Empty the buffer but keep filters and live streaming — "wipe the
     * terminal" so only new events show. Re-pins so the next SSE event lands
     * in the empty list. hasMore stays false on purpose: with cursor=null,
     * scroll-up would otherwise refetch the latest page and undo the clear.
     * History becomes reachable again on the next filter change or enter().
     */
    function clear() {
      if (_abortController) {
        _abortController.abort()
        _abortController = null
      }
      events.value = []
      cursor.value = null
      hasMore.value = false
      atCap.value = false
      error.value = null
      loading.value = false
      _knownIds.clear()
      _pending = []
      _detachedAppends = 0
      _droppedWhileDetached = false
      hiddenMutedCount.value = 0
      scrollStore.setPinned(config.routeName, true)
    }

    function toggleMuted() {
      showMuted.value = !showMuted.value
    }

    // Reconnect / refetch when filters or the show-muted state change.
    const _stopFilterWatch = watch(
      [activeFilters, showMuted],
      () => {
        if (onScreen()) {
          enter()
        }
      },
      { deep: true },
    )

    // After a long SSE outage, or a server resync, the server's 100-event
    // backfill leaves an invisible gap between backfill and live events.
    // While pinned to live, refresh the view from REST so the user sees the
    // actual recent history. While scrolled back, keep the user's buffer and
    // mark the gap so reattach() refetches when they return to live. A feed
    // that is off screen is emptied: its view loads an empty feed when it is
    // activated.
    const _stopReconnectWatch = watch(
      () => stream.reconnectAfterGap.value,
      (count, prev) => {
        if (count === prev) return
        if (!_initialLoadComplete.value) return
        if (!scrollStore.isPinned(config.routeName)) {
          _droppedWhileDetached = true
          return
        }
        if (onScreen()) enter()
        else reset()
      },
    )

    // These event stores are app-lifetime Pinia singletons (single createApp +
    // createPinia, no SSR). onScopeDispose therefore runs only on Pinia/app
    // teardown (HMR, tests, app unmount) — never on route leave — so the stream
    // subscription and watchers are intentionally process-lifetime, matching the
    // "SSE stays connected across route changes" design. This is teardown for
    // disposal, not per-route cleanup.
    onScopeDispose(() => {
      _unsubscribe()
      _stopFilterWatch()
      _stopReconnectWatch()
    })

    return {
      events,
      loading,
      error,
      hasMore,
      atCap,
      connected: stream.connected,
      showMuted,
      hiddenMutedCount,
      enter,
      loadHistory,
      reattach,
      reset,
      clear,
      toggleMuted,
    }
  })
}
