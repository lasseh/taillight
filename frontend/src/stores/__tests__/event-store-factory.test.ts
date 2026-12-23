import { describe, it, expect, vi, beforeEach } from 'vitest'
import { ref, type Ref } from 'vue'

// Mock vue-router before importing the factory.
const route = vi.hoisted(() => ({ name: 'srvlog', query: {} }))
vi.mock('vue-router', () => ({
  useRoute: () => route,
  useRouter: () => ({
    replace: vi.fn(() => Promise.resolve()),
  }),
}))

import { createApp } from 'vue'
import { flushPromises } from '@vue/test-utils'
import { setActivePinia, createPinia } from 'pinia'
import { createEventStore, cursorBefore, SEARCH_WINDOW_MS } from '../event-store-factory'
import { useScrollStore } from '../scroll'

interface TestEvent {
  id: number
  message: string
  muted_by?: number
}

type Page = { data: TestEvent[]; cursor?: string; has_more: boolean }

// Gives an event the time the store needs: one second per id.
const stamp = (e: TestEvent) => ({ ...e, received_at: new Date(e.id * 1000).toISOString() })

function makeStore(
  fetchEvents: (params: URLSearchParams, signal?: AbortSignal) => Promise<Page> = vi.fn(() =>
    Promise.resolve({ data: [] as TestEvent[], has_more: false }),
  ),
  showMuted?: Ref<boolean>,
  activeFilters: Record<string, string> = {},
) {
  // Captures the SSE callback so tests can push events into the store.
  let emit: ((event: ReturnType<typeof stamp>) => void) | null = null
  // Bumped by tests to simulate a long outage or a server resync.
  const reconnectAfterGap = ref(0)
  const useStore = createEventStore<ReturnType<typeof stamp>>({
    id: `test-events-${Math.random()}`,
    routeName: 'srvlog',
    fetchEvents: async (params, signal) => {
      const page = await fetchEvents(params, signal)
      return { ...page, data: page.data.map(stamp) }
    },
    useStream: () => ({
      connected: ref(true),
      reconnectAfterGap,
      subscribe: (cb) => {
        emit = cb
        return () => {}
      },
    }),
    useFilterStore: () => ({ activeFilters }),
    matchesFilters: () => true,
    ...(showMuted && { showMuted: () => showMuted }),
  })
  return { useStore, emit: (event: TestEvent) => emit!(stamp(event)), reconnectAfterGap }
}

// A fake list API over rows 1..last, newest first, 100 per page.
function fakeServer(last: number) {
  const db = { last }
  const fetchEvents = vi.fn(async (params: URLSearchParams): Promise<Page> => {
    const cursor = params.get('cursor')
    const before = cursor ? Number(atob(cursor).split(',')[1]) : db.last + 1
    const data: TestEvent[] = []
    for (let id = before - 1; id >= 1 && data.length < 100; id--) data.push({ id, message: '' })
    const oldest = data[data.length - 1]
    return {
      data,
      ...(oldest && { cursor: cursorBefore(stamp(oldest)) }),
      has_more: (oldest?.id ?? 1) > 1,
    }
  })
  return { db, fetchEvents }
}

// The ids first..last, in order.
const idRange = (first: number, last: number) =>
  Array.from({ length: last - first + 1 }, (_, i) => first + i)

// A fetchEvents whose calls stay pending until the test resolves them. It
// ignores the abort signal, like a response already in hand when the abort
// came.
function deferredFetch() {
  const calls: {
    params: URLSearchParams
    signal: AbortSignal | undefined
    resolve: (p: Page) => void
  }[] = []
  const fetchEvents = vi.fn(
    (params: URLSearchParams, signal?: AbortSignal) =>
      new Promise<Page>((resolve) => calls.push({ params, signal, resolve })),
  )
  return { calls, fetchEvents }
}

describe('createEventStore', () => {
  beforeEach(() => {
    const app = createApp({})
    const pinia = createPinia()
    app.use(pinia)
    setActivePinia(pinia)
  })

  it('starts with empty events', () => {
    const { useStore } = makeStore()
    const store = useStore()
    expect(store.events).toEqual([])
    expect(store.loading).toBe(false)
    expect(store.error).toBeNull()
  })

  it('enter() calls fetchEvents and populates events', async () => {
    const events = [
      { id: 2, message: 'newer' },
      { id: 1, message: 'older' },
    ]
    const fetchEvents = vi.fn(() => Promise.resolve({ data: events, has_more: false }))
    const { useStore } = makeStore(fetchEvents)
    const store = useStore()

    await store.enter()

    expect(fetchEvents).toHaveBeenCalledOnce()
    // Events are reversed to chronological order.
    expect(store.events).toHaveLength(2)
    expect(store.events.map((e) => e.id)).toEqual([1, 2])
  })

  it('loadHistory() appends older events', async () => {
    const page1 = [
      { id: 4, message: 'd' },
      { id: 3, message: 'c' },
    ]
    const page2 = [
      { id: 2, message: 'b' },
      { id: 1, message: 'a' },
    ]

    let call = 0
    const fetchEvents = vi.fn(() => {
      call++
      if (call === 1) return Promise.resolve({ data: page1, cursor: 'c1', has_more: true })
      return Promise.resolve({ data: page2, has_more: false })
    })

    const { useStore } = makeStore(fetchEvents)
    const store = useStore()

    await store.enter()
    expect(store.hasMore).toBe(true)

    await store.loadHistory()
    expect(store.events).toHaveLength(4)
    expect(store.events.map((e) => e.id)).toEqual([1, 2, 3, 4])
    expect(store.hasMore).toBe(false)
  })

  it('reset() drops buffered events and pagination state without refetching', async () => {
    const events = [
      { id: 2, message: 'newer' },
      { id: 1, message: 'older' },
    ]
    const fetchEvents = vi.fn(() => Promise.resolve({ data: events, cursor: 'c1', has_more: true }))
    const { useStore } = makeStore(fetchEvents)
    const store = useStore()

    await store.enter()
    expect(store.events).toHaveLength(2)
    expect(store.hasMore).toBe(true)

    store.reset()

    expect(store.events).toEqual([])
    expect(store.hasMore).toBe(false)
    expect(store.error).toBeNull()
    // No refetch on reset — only the enter() call hit the API.
    expect(fetchEvents).toHaveBeenCalledOnce()
  })

  it('caps SSE appends while detached and counts the rest as missed', async () => {
    const { useStore, emit } = makeStore()
    const store = useStore()
    const scrollStore = useScrollStore()

    await store.enter()
    scrollStore.setPinned('srvlog', false)

    for (let i = 1; i <= 600; i++) {
      emit({ id: i, message: `e${i}` })
    }

    // Only the first 500 append; the remaining 100 are dropped but counted.
    expect(store.events).toHaveLength(500)
    expect(scrollStore.getNewEventCount('srvlog')).toBe(100)
  })

  it('reattach() refetches when events were dropped while detached', async () => {
    const fetchEvents = vi.fn(() => Promise.resolve({ data: [] as TestEvent[], has_more: false }))
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()
    const scrollStore = useScrollStore()

    await store.enter()
    scrollStore.setPinned('srvlog', false)

    for (let i = 1; i <= 501; i++) {
      emit({ id: i, message: `e${i}` })
    }

    store.reattach()
    await vi.waitFor(() => expect(store.loading).toBe(false))

    // enter() ran again to close the gap left by the dropped event.
    expect(fetchEvents).toHaveBeenCalledTimes(2)
    expect(store.events).toEqual([])
  })

  it('clear() empties the buffer but keeps live streaming', async () => {
    const events = [
      { id: 2, message: 'newer' },
      { id: 1, message: 'older' },
    ]
    const fetchEvents = vi.fn(() => Promise.resolve({ data: events, cursor: 'c1', has_more: true }))
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()
    const scrollStore = useScrollStore()

    await store.enter()
    scrollStore.setPinned('srvlog', false)
    expect(store.events).toHaveLength(2)

    store.clear()

    expect(store.events).toEqual([])
    // Scroll-up must not refill history after a clear.
    expect(store.hasMore).toBe(false)
    // Re-pinned, so the pill counter is reset and the next event lands live.
    expect(scrollStore.isPinned('srvlog')).toBe(true)
    // No refetch — only the enter() call hit the API.
    expect(fetchEvents).toHaveBeenCalledOnce()

    // SSE keeps flowing into the emptied buffer.
    emit({ id: 3, message: 'after clear' })
    expect(store.events.map((e) => e.id)).toEqual([3])
  })

  it('reset() during a load discards the late response and clears loading', async () => {
    const { calls, fetchEvents } = deferredFetch()
    const { useStore } = makeStore(fetchEvents)
    const store = useStore()

    void store.enter()
    store.reset()
    calls[0]!.resolve({ data: [{ id: 1, message: 'late' }], has_more: false })
    await flushPromises()

    expect(store.events).toEqual([])
    expect(store.loading).toBe(false)
  })

  it('reset() during the first load leaves live events waiting for the next enter()', async () => {
    const { calls, fetchEvents } = deferredFetch()
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()

    void store.enter()
    store.reset()
    calls[0]!.resolve({ data: [{ id: 1, message: 'late' }], has_more: false })
    await flushPromises()

    // A live event must not refill the buffer, or the list view's
    // empty-buffer check skips enter() and the feed never loads history.
    emit({ id: 2, message: 'live' })
    expect(store.events).toEqual([])

    void store.enter()
    calls[1]!.resolve({ data: [{ id: 3, message: 'history' }], has_more: false })
    await flushPromises()
    expect(store.events.map((e) => e.id)).toEqual([3])
    expect(store.loading).toBe(false)
  })

  it('clear() during the first load discards the late response and keeps live streaming', async () => {
    const { calls, fetchEvents } = deferredFetch()
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()

    void store.enter()
    store.clear()
    calls[0]!.resolve({ data: [{ id: 1, message: 'late' }], has_more: false })
    await flushPromises()
    expect(store.events).toEqual([])

    emit({ id: 2, message: 'live' })
    expect(store.events.map((e) => e.id)).toEqual([2])
  })

  it('reattach() only trims when nothing was dropped', async () => {
    const fetchEvents = vi.fn(() => Promise.resolve({ data: [] as TestEvent[], has_more: false }))
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()
    const scrollStore = useScrollStore()

    await store.enter()
    scrollStore.setPinned('srvlog', false)

    for (let i = 1; i <= 10; i++) {
      emit({ id: i, message: `e${i}` })
    }

    store.reattach()

    // Buffer kept (under MAX_EVENTS), no refetch beyond the initial enter().
    expect(store.events).toHaveLength(10)
    expect(fetchEvents).toHaveBeenCalledOnce()
  })

  it('cursorBefore writes the cursor of model.Cursor.Encode', () => {
    // TestCursor_MatchesTheFrontend in api/internal/model has the same pair.
    expect(cursorBefore({ id: 42, received_at: '2026-12-22T11:00:00.12345+01:00' })).toBe(
      'MTc5NzkzMzYwMDEyMzQ1MDAwMCw0Mg==',
    )
  })

  it('pages back without duplicates after returning to live', async () => {
    const { useStore } = makeStore(fakeServer(300).fetchEvents)
    const store = useStore()

    await store.enter()
    store.reattach()
    await store.loadHistory()

    expect(store.events.map((e) => e.id)).toEqual(idRange(101, 300))
  })

  it('pages back to the rows trimmed at the live cap', async () => {
    const { db, fetchEvents } = fakeServer(300)
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()

    await store.enter()
    for (const id of idRange(301, 2500)) {
      db.last = id
      emit({ id, message: '' })
    }
    expect(store.events).toHaveLength(2000)
    await store.loadHistory()

    expect(store.events.map((e) => e.id)).toEqual(idRange(401, 2500))
  })

  it('keeps live events that arrive while the first page loads', async () => {
    const { calls, fetchEvents } = deferredFetch()
    const { useStore, emit } = makeStore(fetchEvents)
    const store = useStore()

    const entered = store.enter()
    emit({ id: 2, message: 'also in the page' })
    emit({ id: 3, message: 'stored after the query ran' })
    calls[0]!.resolve({ data: [2, 1].map((id) => ({ id, message: '' })), has_more: false })
    await entered

    expect(store.events.map((e) => e.id)).toEqual([1, 2, 3])
  })

  it('a stream gap empties a feed that is off screen, so its view reloads it', async () => {
    const { useStore, reconnectAfterGap } = makeStore(fakeServer(300).fetchEvents)
    const store = useStore()

    await store.enter()
    route.name = 'netlog'
    reconnectAfterGap.value++
    await flushPromises()
    route.name = 'srvlog'

    expect(store.events).toEqual([])
  })

  it('a stream gap on the combined page refetches the feed instead of emptying it', async () => {
    const { useStore, reconnectAfterGap } = makeStore(fakeServer(300).fetchEvents)
    const store = useStore()

    await store.enter()
    route.name = 'feeds'
    reconnectAfterGap.value++
    await flushPromises()
    route.name = 'srvlog'

    expect(store.events).toHaveLength(100)
  })

  it('a stream gap while pinned refetches at once', async () => {
    const fetchEvents = vi.fn(() => Promise.resolve({ data: [] as TestEvent[], has_more: false }))
    const { useStore, reconnectAfterGap } = makeStore(fetchEvents)
    const store = useStore()

    await store.enter()
    reconnectAfterGap.value++
    await flushPromises()

    expect(fetchEvents).toHaveBeenCalledTimes(2)
  })

  it('a stream gap while detached keeps the scrollback and refetches once on reattach', async () => {
    const fetchEvents = vi.fn(() => Promise.resolve({ data: [] as TestEvent[], has_more: false }))
    const { useStore, emit, reconnectAfterGap } = makeStore(fetchEvents)
    const store = useStore()
    const scrollStore = useScrollStore()

    await store.enter()
    scrollStore.setPinned('srvlog', false)
    emit({ id: 1, message: 'kept' })

    reconnectAfterGap.value++
    await flushPromises()

    // No refetch while the user reads scrollback; the buffer is untouched.
    expect(fetchEvents).toHaveBeenCalledOnce()
    expect(store.events.map((e) => e.id)).toEqual([1])

    store.reattach()
    await flushPromises()

    // Returning to live closes the gap with one refetch.
    expect(fetchEvents).toHaveBeenCalledTimes(2)
    expect(store.events).toEqual([])
  })

  describe('muted events', () => {
    it('never hides without a showMuted input', async () => {
      const fetchEvents = vi.fn<(params: URLSearchParams) => Promise<Page>>(() =>
        Promise.resolve({ data: [{ id: 2, message: 'muted', muted_by: 5 }], has_more: false }),
      )
      const { useStore, emit } = makeStore(fetchEvents)
      const store = useStore()

      await store.enter()
      emit({ id: 1, message: 'muted', muted_by: 5 })

      expect(fetchEvents.mock.calls[0]![0].has('hide_muted')).toBe(false)
      expect(store.events.map((e) => e.id)).toEqual([2, 1])
      expect(store.hiddenMutedCount).toBe(0)
    })

    it('sends hide_muted=true while hiding and omits it after toggling to show', async () => {
      const fetchEvents = vi.fn<(params: URLSearchParams) => Promise<Page>>(() =>
        Promise.resolve({ data: [], cursor: 'c1', has_more: true }),
      )
      const { useStore } = makeStore(fetchEvents, ref(false))
      const store = useStore()

      await store.enter()
      expect(fetchEvents.mock.calls[0]![0].get('hide_muted')).toBe('true')
      // Scrollback pages hide too.
      await store.loadHistory()
      expect(fetchEvents.mock.calls[1]![0].get('hide_muted')).toBe('true')

      store.toggleMuted()
      await flushPromises()
      expect(fetchEvents).toHaveBeenCalledTimes(3)
      expect(fetchEvents.mock.calls[2]![0].has('hide_muted')).toBe(false)
    })

    it('drops a muted event while hiding and counts it once, also when re-emitted', async () => {
      const { useStore, emit } = makeStore(undefined, ref(false))
      const store = useStore()

      await store.enter()
      emit({ id: 1, message: 'muted', muted_by: 5 })
      emit({ id: 1, message: 'muted', muted_by: 5 })
      emit({ id: 2, message: 'plain' })

      expect(store.events.map((e) => e.id)).toEqual([2])
      expect(store.hiddenMutedCount).toBe(1)
    })

    it('appends a muted event while showing and leaves the count at 0', async () => {
      const { useStore, emit } = makeStore(undefined, ref(true))
      const store = useStore()

      await store.enter()
      emit({ id: 1, message: 'muted', muted_by: 5 })

      expect(store.events.map((e) => e.id)).toEqual([1])
      expect(store.hiddenMutedCount).toBe(0)
    })

    it('keeps muted drops out of the detached buffer, "new" counter and append limit', async () => {
      const { useStore, emit } = makeStore(undefined, ref(false))
      const store = useStore()
      const scrollStore = useScrollStore()

      await store.enter()
      scrollStore.setPinned('srvlog', false)

      // More muted events than DETACHED_SSE_APPEND_LIMIT (500).
      for (let i = 1; i <= 600; i++) {
        emit({ id: i, message: `m${i}`, muted_by: 5 })
      }
      expect(store.events).toEqual([])
      expect(scrollStore.getNewEventCount('srvlog')).toBe(0)
      expect(store.hiddenMutedCount).toBe(600)

      // The append allowance is untouched, so an unmuted event still lands.
      emit({ id: 601, message: 'plain' })
      expect(store.events.map((e) => e.id)).toEqual([601])
    })

    it('resets the count on clear, enter and reset', async () => {
      const { useStore, emit } = makeStore(undefined, ref(false))
      const store = useStore()
      await store.enter()

      emit({ id: 1, message: 'muted', muted_by: 5 })
      expect(store.hiddenMutedCount).toBe(1)
      store.clear()
      expect(store.hiddenMutedCount).toBe(0)

      emit({ id: 2, message: 'muted', muted_by: 5 })
      expect(store.hiddenMutedCount).toBe(1)
      await store.enter()
      expect(store.hiddenMutedCount).toBe(0)

      emit({ id: 3, message: 'muted', muted_by: 5 })
      expect(store.hiddenMutedCount).toBe(1)
      store.reset()
      expect(store.hiddenMutedCount).toBe(0)
    })

    it('drops marked rows from a hide-mode page without counting them', async () => {
      const page = [
        { id: 3, message: 'plain' },
        { id: 2, message: 'drifted past the SQL exclusion', muted_by: 5 },
        { id: 1, message: 'plain' },
      ]
      const fetchEvents = vi.fn(() => Promise.resolve({ data: page, has_more: false }))
      const { useStore, emit } = makeStore(fetchEvents, ref(false))
      const store = useStore()

      await store.enter()
      expect(store.events.map((e) => e.id)).toEqual([1, 3])
      expect(store.hiddenMutedCount).toBe(0)

      // The dropped id is still known, so its SSE copy is deduped rather
      // than counted as a live hide.
      emit({ id: 2, message: 'drifted past the SQL exclusion', muted_by: 5 })
      expect(store.hiddenMutedCount).toBe(0)
    })

    it('a toggle to hide during a load refetches in hide mode and drops the stale page', async () => {
      const { calls, fetchEvents } = deferredFetch()
      const { useStore, emit } = makeStore(fetchEvents, ref(true))
      const store = useStore()

      void store.enter()
      store.toggleMuted()
      await flushPromises()

      // The toggle superseded the in-flight load instead of being swallowed.
      expect(calls).toHaveLength(2)
      expect(calls[0]!.signal?.aborted).toBe(true)
      expect(calls[1]!.params.get('hide_muted')).toBe('true')

      // The show-mode page lands late, carrying a muted row.
      calls[0]!.resolve({ data: [{ id: 1, message: 'muted', muted_by: 5 }], has_more: false })
      await flushPromises()
      expect(store.loading).toBe(true)
      expect(store.events).toEqual([])
      // Live events wait for the current load, as on any first load.
      emit({ id: 3, message: 'live' })
      expect(store.events).toEqual([])

      calls[1]!.resolve({ data: [{ id: 2, message: 'plain' }], has_more: false })
      await flushPromises()
      expect(store.loading).toBe(false)
      expect(store.events.map((e) => e.id)).toEqual([2, 3])
    })

    it('a toggle to show during a load ends with the show-mode page, even if the stale one lands last', async () => {
      const { calls, fetchEvents } = deferredFetch()
      const { useStore } = makeStore(fetchEvents, ref(false))
      const store = useStore()

      void store.enter()
      store.toggleMuted()
      await flushPromises()

      expect(calls).toHaveLength(2)
      expect(calls[0]!.params.get('hide_muted')).toBe('true')
      expect(calls[1]!.params.has('hide_muted')).toBe(false)

      calls[1]!.resolve({
        data: [
          { id: 2, message: 'muted', muted_by: 5 },
          { id: 1, message: 'plain' },
        ],
        has_more: false,
      })
      await flushPromises()
      calls[0]!.resolve({ data: [{ id: 1, message: 'plain' }], has_more: false })
      await flushPromises()

      expect(store.loading).toBe(false)
      expect(store.events).toEqual(
        [
          { id: 1, message: 'plain' },
          { id: 2, message: 'muted', muted_by: 5 },
        ].map(stamp),
      )
    })

    it('toggleMuted() flips the show state and refetches', async () => {
      const fetchEvents = vi.fn(() => Promise.resolve({ data: [] as TestEvent[], has_more: false }))
      const showMuted = ref(false)
      const { useStore } = makeStore(fetchEvents, showMuted)
      const store = useStore()
      await store.enter()

      store.toggleMuted()
      await flushPromises()

      expect(store.showMuted).toBe(true)
      expect(showMuted.value).toBe(true)
      expect(fetchEvents).toHaveBeenCalledTimes(2)
    })
  })

  // The list API refuses a search without 'from'.
  describe('search window', () => {
    function pagedFetch() {
      return vi.fn<(params: URLSearchParams) => Promise<Page>>(() =>
        Promise.resolve({ data: [], cursor: 'c1', has_more: true }),
      )
    }

    it('sends a default from with a search that has none, the same on every page', async () => {
      const fetchEvents = pagedFetch()
      const { useStore } = makeStore(fetchEvents, undefined, { search: 'disk' })
      const store = useStore()
      const before = Date.now()
      await store.enter()
      await store.loadHistory()

      const froms = fetchEvents.mock.calls.map(([p]) => p.get('from'))
      expect(froms).toHaveLength(2)
      expect(froms[1]).toBe(froms[0])
      const from = Date.parse(froms[0]!)
      expect(from).toBeGreaterThanOrEqual(before - SEARCH_WINDOW_MS)
      expect(from).toBeLessThanOrEqual(Date.now() - SEARCH_WINDOW_MS)
    })

    it('ends the default window at the to bound', async () => {
      const fetchEvents = pagedFetch()
      const to = '2026-10-20T12:00:00.000Z'
      const { useStore } = makeStore(fetchEvents, undefined, { search: 'disk', to })
      await useStore().enter()

      const from = fetchEvents.mock.calls[0]![0].get('from')
      expect(Date.parse(from!)).toBe(Date.parse(to) - SEARCH_WINDOW_MS)
    })

    it.each([
      ['keeps the user-set from', { search: 'disk', from: '2026-09-01T00:00:00.000Z' }],
      ['adds no from without a search', {}],
    ])('%s', async (_name, filters: Record<string, string>) => {
      const fetchEvents = pagedFetch()
      const { useStore } = makeStore(fetchEvents, undefined, filters)
      await useStore().enter()

      expect(fetchEvents.mock.calls[0]![0].get('from')).toBe(filters.from ?? null)
    })
  })
})
