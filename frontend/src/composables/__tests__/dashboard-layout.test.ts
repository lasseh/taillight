// @vitest-environment jsdom
import { describe, it, expect } from 'vitest'
import home from '@/views/HomeView.vue?raw'

const stored = new Map<string, string>()
Object.defineProperty(globalThis, 'localStorage', {
  value: {
    getItem: (k: string) => stored.get(k) ?? null,
    setItem: (k: string, v: string) => stored.set(k, v),
  },
})
const { useDashboardLayout } = await import('../useDashboardLayout')

describe('useDashboardLayout', () => {
  it('knows when every widget on the home page is hidden', () => {
    const ids = [...home.matchAll(/v-if="isVisible\('([^']+)'\)"/g)].map((m) => m[1]!)
    expect(ids.length).toBeGreaterThan(0)

    const { allHidden, hideWidget } = useDashboardLayout()
    for (const id of ids) {
      expect(allHidden.value).toBe(false)
      hideWidget(id)
    }
    expect(allHidden.value).toBe(true)
  })
})
