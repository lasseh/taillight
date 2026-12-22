// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { nextTick, ref } from 'vue'
import { setActivePinia, createPinia } from 'pinia'

const { api, stream } = vi.hoisted(() => {
  const list = () => Promise.resolve({ data: [] })
  return {
    api: {
      getSrvlogSummary: vi.fn(),
      getNetlogSummary: vi.fn(),
      getAppLogSummary: vi.fn(),
      getSrvlogs: vi.fn(list),
      getNetlogs: vi.fn(list),
      getAppLogs: vi.fn(list),
      getSrvlogVolume: vi.fn(list),
      getNetlogVolume: vi.fn(list),
      getAppLogVolume: vi.fn(list),
    },
    stream: { subscribe: vi.fn(), unsubscribe: vi.fn(), gap: null as unknown },
  }
})
vi.mock('@/lib/api', async (original) => ({ ...(await original<object>()), api }))
const useStream = () => ({
  subscribe: () => {
    stream.subscribe()
    return stream.unsubscribe
  },
  reconnectAfterGap: stream.gap,
})
vi.mock('@/composables/useSrvlogStream', () => ({ useSrvlogStream: () => useStream() }))
vi.mock('@/composables/useNetlogStream', () => ({ useNetlogStream: () => useStream() }))
vi.mock('@/composables/useAppLogStream', () => ({ useAppLogStream: () => useStream() }))

import { ApiError } from '@/lib/api'
import { useHomeStore } from '../home'

const summaries = [api.getSrvlogSummary, api.getNetlogSummary, api.getAppLogSummary]
const answer = (total: number) => Promise.resolve({ data: { total, previous_total: 0 } })
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms)
const SECOND = 1000
const MINUTE = 60 * SECOND

let store: ReturnType<typeof useHomeStore>

beforeEach(() => {
  vi.useFakeTimers()
  vi.clearAllMocks()
  vi.stubGlobal('localStorage', { getItem: () => null, setItem: () => {} })
  stream.gap = ref(0)
  for (const fn of summaries) fn.mockImplementation(() => answer(1))
  setActivePinia(createPinia())
  store = useHomeStore()
})
afterEach(() => {
  store.stopRefresh()
  vi.useRealTimers()
})

describe('home store — polling', () => {
  it('refreshes the summaries every 30 seconds and the heatmaps every 5 minutes', async () => {
    store.startRefresh()
    await wait(4 * MINUTE + 59 * SECOND)
    expect(api.getSrvlogSummary).toHaveBeenCalledTimes(10)
    expect(api.getSrvlogVolume).toHaveBeenCalledTimes(1)
    await wait(MINUTE)
    expect(api.getSrvlogVolume).toHaveBeenCalledTimes(2)
  })

  it('keeps one poll going when the server is slow to come back', async () => {
    for (const fn of summaries) fn.mockImplementation(() => Promise.reject(new TypeError('down')))
    store.startRefresh()
    await wait(0)
    expect(store.error).toBe('connection')
    expect(stream.unsubscribe).toHaveBeenCalledTimes(3)

    // Each reply now takes longer than the 5 second retry.
    for (const fn of summaries) {
      fn.mockImplementation(async () => {
        await new Promise((r) => setTimeout(r, 12 * SECOND))
        return answer(1)
      })
    }
    await wait(20 * SECOND)
    expect(store.error).toBeNull()
    expect(stream.subscribe).toHaveBeenCalledTimes(6)

    vi.clearAllMocks()
    for (const fn of summaries) fn.mockImplementation(() => answer(1))
    await wait(5 * MINUTE)
    expect(api.getSrvlogSummary.mock.calls.length).toBeLessThanOrEqual(10)
  })

  it('goes back to live events when one feed keeps failing after an outage', async () => {
    for (const fn of summaries)
      fn.mockImplementation(() => Promise.reject(new ApiError(502, 'bad_gateway', '')))
    store.startRefresh()
    await wait(0)
    for (const fn of summaries) fn.mockImplementation(() => answer(1))
    api.getNetlogSummary.mockImplementation(() =>
      Promise.reject(new ApiError(500, 'query_failed', '')),
    )
    await wait(5 * SECOND)
    expect(store.error).toContain('netlog')
    expect(stream.subscribe).toHaveBeenCalledTimes(6)
  })

  it('stops for good when the page is left while a reply is on its way', async () => {
    store.startRefresh()
    store.stopRefresh()
    await wait(5 * MINUTE)
    expect(api.getSrvlogSummary).toHaveBeenCalledTimes(1)
  })

  it('ignores a late reply for the range that was left', async () => {
    let late: (res: unknown) => void = () => {}
    api.getSrvlogSummary.mockImplementationOnce(() => new Promise((r) => (late = r)))
    store.startRefresh()
    api.getSrvlogSummary.mockImplementation(() => answer(5))
    store.setRange('1h')
    await wait(0)
    late({ data: { total: 999, previous_total: 0 } })
    await wait(0)
    expect(store.srvlogSummary?.total).toBe(5)
  })

  it('reloads the recent events after a gap in the stream, and says when that fails', async () => {
    store.startRefresh()
    await wait(0)
    expect(store.recentFailed).toBe(false)
    api.getSrvlogs.mockImplementationOnce(() => Promise.reject(new Error('timeout')))
    ;(stream.gap as { value: number }).value++
    await nextTick()
    await wait(0)
    expect(api.getSrvlogs).toHaveBeenCalledTimes(2)
    expect(store.recentFailed).toBe(true)
  })
})
