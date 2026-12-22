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
import { useScrollStore } from '@/stores/scroll'

const escape = () =>
  document.dispatchEvent(new KeyboardEvent('keydown', { code: 'Escape', key: 'Escape' }))

function mountFeeds() {
  const reattach = { netlog: vi.fn(), srvlog: vi.fn() }
  const feed = ref<'netlog' | 'srvlog'>('netlog')
  const pinia = createPinia()
  const wrapper = mount(
    () =>
      h(KeepAlive, null, () =>
        h(EventTable as never, {
          key: feed.value,
          routeName: feed.value,
          events: [{ id: 1 }],
          loading: false,
          error: null,
          hasMore: false,
          atCap: false,
          loadHistory: () => {},
          reattach: reattach[feed.value],
        }),
      ),
    { global: { plugins: [pinia] }, attachTo: document.body },
  )
  return { reattach, feed, pinia, wrapper }
}

describe('EventTable — scroll position', () => {
  it('keeps the place of a feed that leaves the page', async () => {
    const { feed, pinia, wrapper } = mountFeeds()
    const el = wrapper.find('[role=log]').element
    // As in a browser: an element that is not in the page reads 0.
    Object.defineProperty(el, 'scrollTop', { get: () => (el.isConnected ? 500 : 0) })
    Object.defineProperty(el, 'scrollHeight', { get: () => 2000 })
    el.dispatchEvent(new Event('scroll'))
    feed.value = 'srvlog'
    await nextTick()
    expect(useScrollStore(pinia).getPosition('netlog')).toEqual({ top: 500, isPinned: false })
    wrapper.unmount()
  })
})

describe('EventTable — Escape', () => {
  it('jumps to live only on the feed that is on screen', async () => {
    const { reattach, feed, wrapper } = mountFeeds()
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
