// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import LoginView from '../LoginView.vue'
import { useAuthStore } from '@/stores/auth'

// The auth store imports the app's router; the view gets its own below.
vi.mock('@/router', () => ({ default: {} }))

let wrapper: VueWrapper | undefined

async function mountLogin(apiError: string | null = null) {
  setActivePinia(createPinia())
  useAuthStore().apiError = apiError
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/login', component: LoginView }],
  })
  await router.push('/login')
  wrapper = mount(LoginView, { global: { plugins: [router] } })
  return wrapper
}

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('LoginView retries', () => {
  it('keeps trying while the server is away, but not once it answers', async () => {
    vi.useFakeTimers()
    await mountLogin('Network error')
    expect(wrapper!.text()).toContain('Cannot connect to server')
    const auth = useAuthStore()
    const init = vi.spyOn(auth, 'init').mockResolvedValue()
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ oidc: true })))

    await vi.advanceTimersByTimeAsync(10 * 60_000)
    init.mockClear()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(init).toHaveBeenCalledTimes(6)

    auth.apiError = null // it answers: login needed
    await vi.advanceTimersByTimeAsync(10_000)
    init.mockClear()
    expect(wrapper!.text()).toContain('SSO') // learned only now that there is SSO
    await vi.advanceTimersByTimeAsync(10 * 60_000)
    expect(init).not.toHaveBeenCalled()
    vi.useRealTimers()
  })
})
