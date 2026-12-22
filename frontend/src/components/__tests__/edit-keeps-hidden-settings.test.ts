// @vitest-environment jsdom
import { describe, it, expect, afterEach, vi } from 'vitest'
import { mount, flushPromises, type VueWrapper } from '@vue/test-utils'
import NotificationRules from '../NotificationRules.vue'
import NotificationChannels from '../NotificationChannels.vue'
import { api } from '@/lib/api'
import type { NotificationChannel, NotificationRule } from '@/types/notification'

// jsdom has no layout, so focus-trap finds nothing it could focus.
vi.mock('@/composables/useFocusTrap', () => ({ useFocusTrap: () => {} }))

// An update replaces the whole rule or channel. Settings made through the API
// that the form has no field for must be sent back, or saving erases them.
const channel = {
  id: 3,
  name: 'phone',
  type: 'ntfy',
  enabled: true,
  config: { server_url: 'https://ntfy.example', topic: 'alerts', priority: 5 },
} as unknown as NotificationChannel
const rule = {
  id: 7,
  name: 'link down',
  enabled: true,
  event_kind: 'netlog',
  channel_ids: [3],
  group_by: 'hostname,programname',
  silence_ms: 1000,
  silence_max_ms: 1000,
  coalesce_ms: 0,
} as unknown as NotificationRule

let wrapper: VueWrapper
afterEach(() => {
  wrapper.unmount()
  vi.restoreAllMocks()
})

async function click(text: string) {
  const buttons = [...document.querySelectorAll('button')]
  buttons.find((b) => b.textContent!.trim() === text)!.click() // the form sits outside the wrapper
  await flushPromises()
}

describe('editing keeps settings the form does not show', () => {
  it('group_by of a rule', async () => {
    vi.spyOn(api, 'listRules').mockResolvedValue({ data: [rule] })
    vi.spyOn(api, 'listChannels').mockResolvedValue({ data: [channel] })
    const update = vi.spyOn(api, 'updateRule').mockResolvedValue({ data: rule })
    wrapper = mount(NotificationRules, { attachTo: document.body })
    await flushPromises()
    await click('edit')
    await click('save changes')
    expect(update.mock.calls[0]![1]).toMatchObject({ group_by: 'hostname,programname' })
  })

  it('priority of an ntfy channel', async () => {
    vi.spyOn(api, 'listChannels').mockResolvedValue({ data: [channel] })
    const update = vi.spyOn(api, 'updateChannel').mockResolvedValue({ data: channel })
    wrapper = mount(NotificationChannels, { attachTo: document.body })
    await flushPromises()
    await click('edit')
    await click('save changes')
    expect(update.mock.calls[0]![1]).toMatchObject({ config: { priority: 5 } })
  })
})
