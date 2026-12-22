// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'

const { auth, push } = vi.hoisted(() => ({
  auth: { user: null as { username: string } | null },
  push: vi.fn(),
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/router', () => ({
  default: { push, currentRoute: { value: { fullPath: '/netlog?hostname=r1' } } },
}))

import { checkSession } from '@/lib/api'

const answer = (status: number) =>
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('{}', { status })))

beforeEach(() => {
  push.mockClear()
  auth.user = { username: 'u' }
})
afterEach(() => vi.unstubAllGlobals())

describe('checkSession', () => {
  it('goes to the login page, and back to this page after it, when the session ended', async () => {
    answer(401)
    await checkSession()
    expect(auth.user).toBeNull()
    expect(push).toHaveBeenCalledExactlyOnceWith({
      name: 'login',
      query: { redirect: '/netlog?hostname=r1' },
    })
  })

  it.each([200, 502, 503])('leaves the user alone on %i', async (status) => {
    answer(status)
    await checkSession()
    expect(auth.user).not.toBeNull()
    expect(push).not.toHaveBeenCalled()
  })
})
