// @vitest-environment jsdom
import { describe, it, expect, vi } from 'vitest'
import { h, KeepAlive, nextTick, ref } from 'vue'
import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'

vi.mock('@/composables/useFullscreen', async () => {
  const active = (await import('vue')).ref(false)
  return {
    useFullscreen: () => ({ active }),
    isTextInput: (el: Element | null) => el?.tagName === 'INPUT',
  }
})
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe() {}
    disconnect() {}
  },
)
window.HTMLElement.prototype.scrollTo = vi.fn()

import EventTable from '../EventTable.vue'

const escape = () =>
  document.dispatchEvent(new KeyboardEvent('keydown', { code: 'Escape', key: 'Escape' }))

describe('EventTable — Escape', () => {
  it('jumps to live only on the feed that is on screen', async () => {
    const reattach = { netlog: vi.fn(), srvlog: vi.fn() }
    const feed = ref<'netlog' | 'srvlog'>('netlog')
    const wrapper = mount(
      () =>
        h(KeepAlive, null, () =>
          h(EventTable as never, {
            key: feed.value,
            routeName: feed.value,
            events: [],
            loading: false,
            error: null,
            hasMore: false,
            atCap: false,
            loadHistory: () => {},
            reattach: reattach[feed.value],
          }),
        ),
      { global: { plugins: [createPinia()] }, attachTo: document.body },
    )
    feed.value = 'srvlog'
    await nextTick()
    escape()
    expect(reattach.srvlog).toHaveBeenCalledTimes(1)
    expect(reattach.netlog).not.toHaveBeenCalled()

    const input = document.body.appendChild(document.createElement('input'))
    input.focus()
    escape()
    expect(reattach.srvlog).toHaveBeenCalledTimes(1)
    input.remove()

    wrapper.unmount()
    escape()
    expect(reattach.srvlog).toHaveBeenCalledTimes(1)
  })
})
