// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { ApiError } from '@/lib/api'
import { usePolling } from '../usePolling'

beforeEach(() => void vi.useFakeTimers())
afterEach(() => void vi.useRealTimers())

describe('usePolling after an error', () => {
  it.each([
    [404, 1],
    [429, 4],
    [502, 4],
  ])('status %i: asks %i times in 9 seconds', async (status, calls) => {
    const fetcher = vi.fn().mockRejectedValue(new ApiError(status, 'x', 'x'))
    const wrapper = mount({
      setup() {
        void usePolling(fetcher, () => true, 3000).start()
        return () => null
      },
    })
    await vi.advanceTimersByTimeAsync(9000)
    expect(fetcher).toHaveBeenCalledTimes(calls)
    wrapper.unmount()
  })
})
