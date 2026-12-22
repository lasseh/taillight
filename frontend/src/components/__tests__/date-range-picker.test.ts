// @vitest-environment jsdom
import { describe, it, expect, afterEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import DateRangePicker from '../DateRangePicker.vue'

// Picks a range at 15:00 on 22 December 2026 and returns what is applied.
async function pick(side: { from?: [string, string]; to?: [string, string] }) {
  vi.useFakeTimers({ now: new Date(2026, 11, 22, 15), toFake: ['Date'] })
  const wrapper = mount(DateRangePicker, { props: { from: '', to: '' } })
  await wrapper.get('button').trigger('click')
  const dates = wrapper.findAll('input[type="date"]')
  const selects = wrapper.findAll('select') // from hour, from minute, to hour, to minute
  for (const [i, value] of [side.from, side.to].entries()) {
    if (!value) continue
    await dates[i]!.setValue(value[0])
    await selects[i * 2]!.setValue(value[1])
  }
  const apply = wrapper.findAll('button').find((b) => b.text() === 'apply')
  await apply!.trigger('click')
  return {
    from: wrapper.emitted('update:from')?.[0]?.[0],
    to: wrapper.emitted('update:to')?.[0]?.[0],
  }
}

const local = (day: number, hour: number) => new Date(2026, 11, day, hour).toISOString()

describe('DateRangePicker', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('leaves a side open when it was not filled in', async () => {
    expect(await pick({ from: ['2026-12-22', '10'] })).toEqual({ from: local(22, 10), to: '' })
    expect(await pick({ to: ['2026-12-21', '08'] })).toEqual({ from: '', to: local(21, 8) })
    expect(await pick({})).toEqual({ from: '', to: '' })
  })

  it('reads a time without a date as today', async () => {
    expect(await pick({ from: ['', '10'] })).toEqual({ from: local(22, 10), to: '' })
  })

  it('swaps a range given backwards', async () => {
    expect(await pick({ from: ['2026-12-22', '10'], to: ['2026-12-21', '08'] })).toEqual({
      from: local(21, 8),
      to: local(22, 10),
    })
  })
})
