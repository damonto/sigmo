import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'

import ReminderBadge from '@/components/ReminderBadge.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}))

enableAutoUnmount(afterEach)

const mountBadge = () =>
  mount(ReminderBadge, {
    attachTo: document.body,
    props: {
      profileName: 'Travel',
      reminder: {
        nextAt: new Date(2026, 6, 18, 10, 30, 0, 0).toISOString(),
        repeatDays: 7,
        content: 'Renew the plan',
      },
    },
  })

describe('ReminderBadge', () => {
  it('opens details on desktop hover', async () => {
    const wrapper = mountBadge()

    await wrapper.get('button').trigger('pointerenter', { pointerType: 'mouse' })
    // The popover loads its content asynchronously on first open.
    await vi.dynamicImportSettled()

    expect(document.body.textContent).toContain('Renew the plan')
  })

  it('opens the editor on click without opening the preview', async () => {
    const wrapper = mountBadge()

    await wrapper.get('button').trigger('click')
    await vi.dynamicImportSettled()

    expect(wrapper.emitted('edit')).toEqual([[]])
    expect(document.body.textContent).not.toContain('Renew the plan')
  })

  it('opens details on keyboard focus', async () => {
    const wrapper = mountBadge()
    const button = wrapper.get('button')
    vi.spyOn(button.element, 'matches').mockReturnValue(true)

    await button.trigger('focus')
    await vi.dynamicImportSettled()

    expect(document.body.textContent).toContain('Renew the plan')
  })
})
