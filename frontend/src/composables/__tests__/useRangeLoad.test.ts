import { describe, it, expect } from 'vitest'
import { useRangeLoad } from '../useRangeLoad'

/** A load whose replies the test sends itself, in any order. */
function setup() {
  const replies: { ok: (v: string) => void; fail: (e: Error) => void }[] = []
  const applied: string[] = []
  const state = useRangeLoad(
    () => new Promise<string>((ok, fail) => replies.push({ ok, fail })),
    (v) => applied.push(v),
    'failed',
  )
  return { ...state, replies, applied }
}

describe('useRangeLoad', () => {
  it('drops a slow reply for the range that was left', async () => {
    const s = setup()
    const slow = s.setPreset('30d', '6h')
    const fast = s.setPreset('1h', '1m')
    s.replies[1]!.ok('1h data')
    await fast
    s.replies[0]!.ok('30d data')
    await slow
    expect(s.applied).toEqual(['1h data'])
    expect(s.loading.value).toBe(false)
  })

  it('shows loading for a new range but not for a refresh', async () => {
    const s = setup()
    const first = s.setPreset('1h', '1m')
    expect(s.loading.value).toBe(true)
    s.replies[0]!.ok('a')
    await first
    const refresh = s.setPreset('1h', '1m')
    expect(s.loading.value).toBe(false)
    s.replies[1]!.fail(new Error('timeout'))
    await refresh
    expect(s.error.value).toBe('timeout')

    const other = s.setPreset('6h', '5m')
    expect(s.loading.value).toBe(true)
    s.replies[2]!.ok('b')
    await other
    expect(s.error.value).toBeNull()
    expect(s.applied).toEqual(['a', 'b'])
  })
})
