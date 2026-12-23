// @vitest-environment jsdom
import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import ModalShell from '../ModalShell.vue'

// jsdom has no layout, so focus-trap finds nothing it could focus.
vi.mock('@/composables/useFocusTrap', () => ({ useFocusTrap: () => {} }))

describe('ModalShell', () => {
  it('closes on a click outside, not on a drag that ends there', () => {
    const wrapper = mount(ModalShell, {
      props: { open: true, title: 'Add Rule', saveLabel: 'create rule' },
      slots: { default: '<input />' },
      attachTo: document.body,
    })
    const input = document.querySelector('input')!
    const overlay = document.querySelector('[role=dialog]')!.parentElement!
    const fire = (el: Element, type: string) =>
      el.dispatchEvent(new MouseEvent(type, { bubbles: true }))

    fire(input, 'mousedown')
    fire(overlay, 'click') // the browser clicks what holds both ends of the drag
    expect(wrapper.emitted('close')).toBeUndefined()

    fire(overlay, 'mousedown')
    fire(overlay, 'click')
    expect(wrapper.emitted('close')).toHaveLength(1)
    wrapper.unmount()
  })

  it('closes on Escape, wherever the focus is, only while open', async () => {
    const onClose = vi.fn()
    const wrapper = mount(ModalShell, { props: { open: true, title: 'Add Rule', onClose } })
    const press = (key: string) =>
      document.body.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }))

    press('a')
    expect(onClose).not.toHaveBeenCalled()
    press('Escape')
    expect(onClose).toHaveBeenCalledTimes(1)

    await wrapper.setProps({ open: false })
    press('Escape')
    await wrapper.setProps({ open: true })
    wrapper.unmount()
    press('Escape')
    expect(onClose).toHaveBeenCalledTimes(1)
  })
})
