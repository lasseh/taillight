// @vitest-environment jsdom
import { expect, it, vi } from 'vitest'

// Column visibility keeps the removed feeds here; jsdom has no localStorage.
const saved = vi.hoisted(() => {
  const mem: Record<string, string> = {}
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => mem[k] ?? null,
    setItem: (k: string, v: string) => {
      mem[k] = v
    },
  })
  return mem
})

import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import AllFeedsView from '../AllFeedsView.vue'
import { useScrollStore } from '@/stores/scroll'

// The auth store imports the app's router; the view gets its own below.
vi.mock('@/router', () => ({ default: {} }))

it('removes feeds, remembers it, and brings them all back on reset', async () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: ['feeds', 'netlog', 'srvlog', 'applog'].map((name) => ({
      path: `/${name}`,
      name,
      component: AllFeedsView,
    })),
  })
  await router.push('/feeds')
  const wrapper = mount(AllFeedsView, {
    global: {
      plugins: [pinia, router],
      stubs: { NetlogTable: true, SrvlogTable: true, AppLogTable: true },
    },
  })
  const shown = () =>
    wrapper
      .findAll('section')
      .filter((s) => (s.element as HTMLElement).style.display !== 'none')
      .map((s) => s.find('a').text())
  const remove = (feed: string) =>
    wrapper.get(`[aria-label="Remove ${feed} from this page"]`).trigger('click')
  const reset = () => wrapper.findAll('button').find((b) => /reset layout/i.test(b.text()))

  expect(shown()).toEqual(['netlog', 'srvlog', 'applog'])
  expect(reset()).toBeUndefined()

  await remove('netlog')
  expect(shown()).toEqual(['srvlog', 'applog'])
  expect(saved['taillight.feeds.netlog.visible']).toBe('false')

  await remove('srvlog')
  await remove('applog')
  expect(shown()).toEqual([])

  await reset()!.trigger('click')
  expect(shown()).toEqual(['netlog', 'srvlog', 'applog'])
  expect(saved['taillight.feeds.netlog.visible']).toBe('true')

  // Reset scrolls to the newest rows, except where the user has scrolled up.
  const scroll = useScrollStore()
  scroll.setPinned('srvlog', false)
  await remove('netlog')
  await reset()!.trigger('click')
  expect(['netlog', 'srvlog', 'applog'].map(scroll.getJumpSignal)).toEqual([2, 1, 2])
})
