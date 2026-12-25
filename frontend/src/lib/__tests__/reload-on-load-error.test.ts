// @vitest-environment jsdom
import { describe, it, expect, beforeEach, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import { flushPromises } from '@vue/test-utils'
import { reloadOnLoadError } from '../reload-on-load-error'

const page = { template: '<div />' }

function setup() {
  const loadPage = vi.fn()
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', component: page },
      { path: '/:rest(.*)*', component: () => Promise.reject(new TypeError('no such script')) },
    ],
  })
  reloadOnLoadError(router, loadPage)
  const open = async (path: string) => {
    await router.push(path).catch(() => {})
    await flushPromises()
  }
  return { loadPage, open }
}

const stored = new Map<string, string>()
beforeEach(() => {
  stored.clear()
  vi.stubGlobal('sessionStorage', {
    getItem: (k: string) => stored.get(k) ?? null,
    setItem: (k: string, v: string) => stored.set(k, v),
    removeItem: (k: string) => stored.delete(k),
  })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true }))
})

describe('reloadOnLoadError', () => {
  it('loads the page from the server, once until a page opens again', async () => {
    const { loadPage, open } = setup()
    await open('/gone')
    expect(loadPage).toHaveBeenCalledExactlyOnceWith(window.location.origin + '/gone')
    await open('/gone')
    expect(loadPage).toHaveBeenCalledTimes(1)

    await open('/')
    await open('/gone')
    expect(loadPage).toHaveBeenCalledTimes(2)
  })

  it('stays on this site when the path starts with two slashes', async () => {
    const { loadPage, open } = setup()
    await open('//other.example/page')
    const url = new URL(loadPage.mock.calls[0]![0], window.location.href)
    expect(url.origin).toBe(window.location.origin)
  })

  it('stays on the page while the server is away', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('down')))
    const { loadPage, open } = setup()
    await open('/gone')
    expect(loadPage).not.toHaveBeenCalled()
  })
})
