import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import EsimProfileSection from '@/components/esim/EsimProfileSection.vue'
import type { ScheduledAutomation } from '@/types/automation'
import type { EsimProfile } from '@/types/esim'

enableAutoUnmount(afterEach)

const updateEsimNickname = vi.hoisted(() => vi.fn())
const enableEsim = vi.hoisted(() => vi.fn())
const saveEsimReminder = vi.hoisted(() => vi.fn())
const deleteEsim = vi.hoisted(() => vi.fn())

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key,
  }),
}))

vi.mock('@/apis/esim', () => ({
  useEsimApi: () => ({
    enableEsim,
    updateEsimNickname,
    deleteEsim,
  }),
}))

vi.mock('@/apis/reminder', () => ({
  useReminderApi: () => ({
    saveEsimReminder,
    deleteEsimReminder: vi.fn(),
  }),
}))

const profiles: EsimProfile[] = [
  {
    id: 'active',
    seId: 'default',
    seLabel: 'eUICC',
    name: 'Active',
    iccid: 'iccid-active',
    isdPAID: 'A000000559',
    enabled: true,
    serviceProviderName: 'Carrier Active',
    profileName: 'Active Line',
    profileNickname: 'Active',
    profileStateName: 'enabled',
    profileClass: 'operational',
    profileOwner: { mcc: '208', mnc: '09', gid1: '6332' },
    regionCode: 'US',
  },
  {
    id: 'inactive',
    seId: 'default',
    seLabel: 'eUICC',
    name: 'Inactive',
    iccid: 'iccid-inactive',
    enabled: false,
    serviceProviderName: 'Carrier Inactive',
    profileName: 'Inactive Line',
    profileStateName: 'disabled',
    profileClass: 'operational',
    profileOwner: { mcc: '310', mnc: '260' },
    regionCode: 'US',
  },
]

const stubs = {
  AlertDialog: { props: ['open'], template: '<div v-if="open"><slot /></div>' },
  AlertDialogCancel: { template: '<button type="button"><slot /></button>' },
  AlertDialogContent: { template: '<div><slot /></div>' },
  AlertDialogDescription: { template: '<p><slot /></p>' },
  AlertDialogFooter: { template: '<div><slot /></div>' },
  AlertDialogHeader: { template: '<div><slot /></div>' },
  AlertDialogTitle: { template: '<p><slot /></p>' },
  Badge: { template: '<span><slot /></span>' },
  Button: {
    props: ['disabled', 'type'],
    template:
      '<button v-bind="$attrs" :type="type || \'button\'" :disabled="disabled"><slot /></button>',
  },
  Dialog: { props: ['open'], template: '<div v-if="open"><slot /></div>' },
  DialogContent: { template: '<div><slot /></div>' },
  DialogDescription: { template: '<p><slot /></p>' },
  DialogFooter: { template: '<div><slot /></div>' },
  DialogHeader: { template: '<div><slot /></div>' },
  DialogTitle: { template: '<h2><slot /></h2>' },
  DropdownMenu: {
    name: 'DropdownMenu',
    emits: ['update:open'],
    template: '<div><slot /></div>',
  },
  DropdownMenuContent: { template: '<div><slot /></div>' },
  DropdownMenuItem: {
    props: ['disabled'],
    template: '<button type="button" :disabled="disabled"><slot /></button>',
  },
  DropdownMenuSeparator: { template: '<hr />' },
  DropdownMenuTrigger: { template: '<div><slot /></div>' },
  EsimProfileAvatar: { template: '<span />' },
  HistoryAssignments: {
    props: ['sourceId'],
    template: '<div data-testid="history-assignment">{{ sourceId }}</div>',
  },
  EsimProfileDetailsDialog: {
    props: ['open', 'profile'],
    template:
      '<section v-if="open" data-testid="profile-details"><span>{{ profile?.serviceProviderName }}</span><span>{{ profile?.profileName }}</span><span>{{ profile?.profileOwner?.mcc }}</span></section>',
  },
  Skeleton: { template: '<span />' },
  Spinner: { template: '<span v-bind="$attrs" />' },
  Switch: {
    props: ['modelValue', 'disabled'],
    emits: ['update:modelValue'],
    template:
      '<span role="switch" :aria-checked="modelValue ? \'true\' : \'false\'" :aria-disabled="disabled ? \'true\' : undefined" @click="$emit(\'update:modelValue\', !modelValue)"><slot /></span>',
  },
}

const mountSection = (props: Record<string, unknown> = {}, realDialog = false) =>
  mount(EsimProfileSection, {
    attachTo: realDialog ? document.body : undefined,
    props: {
      profiles: profiles.map((profile) => ({ ...profile })),
      modemId: 'modem-1',
      wifiCallingAvailable: true,
      'onUpdate:profiles': () => {},
      ...props,
    },
    global: {
      stubs: {
        ...stubs,
        ...(realDialog
          ? {
              Dialog: false,
              DialogContent: false,
              DialogHeader: false,
              DialogTitle: false,
              DialogDescription: false,
              DialogFooter: false,
              DialogPortal: { template: '<div><slot /></div>' },
            }
          : {}),
      },
    },
  })

const buttonWithText = (wrapper: ReturnType<typeof mountSection>, text: string, index = 0) => {
  const button = wrapper.findAll('button').filter((item) => item.text().includes(text))[index]
  if (!button) {
    throw new Error(`button containing ${text} not found`)
  }
  return button
}

describe('EsimProfileSection', () => {
  it('opens the selected reminder from the profile summary', async () => {
    const nextAt = new Date(2099, 10, 20, 10, 30).toISOString()
    const wrapper = mountSection({
      profiles: profiles.map((profile) => ({
        ...profile,
        reminder: { nextAt, content: `Reminder for ${profile.name}` },
      })),
    })

    await buttonWithText(wrapper, 'modemDetail.reminder.nextAt', 1).trigger('click')

    expect(wrapper.get('#reminder-content').element).toHaveProperty(
      'value',
      'Reminder for Inactive',
    )
    expect(wrapper.get('#reminder-time').element).toHaveProperty('value', '2099-11-20T10:30')
  })

  it.each(['2026-11-30T12:00:00Z', null])(
    'edits the action beside its matching line with next run %s',
    async (nextAt) => {
      const schedule = {
        id: 'automation-1',
        profileId: 'iccid-inactive',
        seId: 'default',
        actionType: 'call',
        nextAt,
      } satisfies ScheduledAutomation
      const wrapper = mountSection({
        automationSchedules: new Map([
          ['default:iccid-inactive', schedule],
          ['other-element:iccid-active', { ...schedule, id: 'wrong', actionType: 'data' }],
        ]),
      })

      const badge = buttonWithText(wrapper, 'automation.call')
      if (nextAt === null) {
        expect(wrapper.findAll('time')).toHaveLength(0)
      } else {
        expect(badge.get('time').attributes('datetime')).toBe(nextAt)
        expect(wrapper.findAll('time')).toHaveLength(1)
      }
      await badge.trigger('click')
      expect(wrapper.emitted('open-automations')).toEqual([[profiles[1]]])
    },
  )

  it('offers Automations separately from Reminder', async () => {
    const wrapper = mountSection()
    const reminder = buttonWithText(wrapper, 'modemDetail.reminder.title').element
    const automation = buttonWithText(wrapper, 'automation.title')

    expect(reminder.nextElementSibling?.tagName).toBe('HR')
    expect(reminder.nextElementSibling?.nextElementSibling).toBe(automation.element)
    await automation.trigger('click')
    expect(wrapper.emitted('open-automations')).toEqual([[profiles[0]]])
  })

  it.each([
    { number: '+12025550123', expected: '+1 (202) 555-0123' },
    { number: ' +12025550123 ', expected: '+1 (202) 555-0123' },
    { number: undefined, expected: 'modemDetail.esim.lineNoNumber' },
    { number: '', expected: 'modemDetail.esim.lineNoNumber' },
    { number: '  ', expected: 'modemDetail.esim.lineNoNumber' },
  ])(
    'shows the number or placeholder for active and inactive profiles: $number',
    ({ number, expected }) => {
      const wrapper = mountSection({
        profiles: profiles.map((profile) => ({ ...profile, number })),
      })
      expect(wrapper.text()).toContain('Active')
      expect(wrapper.text()).toContain('Inactive')
      expect(wrapper.findAll('p').filter((item) => item.text() === expected)).toHaveLength(2)
      expect(wrapper.text()).not.toContain('iccid-active')
      expect(wrapper.text()).not.toContain('iccid-inactive')
    },
  )

  afterEach(() => {
    vi.restoreAllMocks()
  })

  beforeEach(() => {
    enableEsim.mockReset()
    saveEsimReminder.mockReset()
    updateEsimNickname.mockReset()
    updateEsimNickname.mockResolvedValue(undefined)
    deleteEsim.mockReset()
    deleteEsim.mockResolvedValue(undefined)
  })

  it('withdraws delete confirmation when the refreshed profile is active', async () => {
    const wrapper = mountSection()
    await buttonWithText(wrapper, 'actions.delete', 1).trigger('click')
    expect(wrapper.text()).toContain('modemDetail.confirm.delete')
    await wrapper.setProps({ profiles: profiles.map((item) => ({ ...item, enabled: true })) })
    expect(wrapper.text()).not.toContain('modemDetail.confirm.delete')
    expect(deleteEsim).not.toHaveBeenCalled()
  })

  it('does not remove another secure element with the same local ID', async () => {
    const other = { ...profiles[1], seId: 'other' }
    const wrapper = mountSection({ profiles: [...profiles, other] })
    await buttonWithText(wrapper, 'actions.delete', 1).trigger('click')
    await buttonWithText(wrapper, 'actions.confirm').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:profiles')).toEqual([[[profiles[0], other]]])
  })

  it('keeps reminder edits across refreshes and patches the latest inventory', async () => {
    const wrapper = mountSection()
    await buttonWithText(wrapper, 'reminder.title').trigger('click')
    const nextAt = new Date(2099, 10, 20, 10, 30).toISOString()
    await wrapper.get('#reminder-content').setValue('Keep this draft')
    await wrapper.get('#reminder-time').setValue('2099-11-20T10:30')
    const current = { ...profiles[0], name: 'New carrier', reminder: { nextAt, content: 'Old' } }
    await wrapper.setProps({ profiles: [current] })
    expect(wrapper.get('#reminder-content').element).toHaveProperty('value', 'Keep this draft')
    saveEsimReminder.mockResolvedValueOnce({ nextAt, content: 'Keep this draft' })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.emitted('update:profiles')).toEqual([
      [
        [
          {
            ...current,
            reminder: { nextAt, content: 'Keep this draft' },
          },
        ],
      ],
    ])
    expect(current.reminder.content).toBe('Old')
  })

  it('ignores a late enable after returning to the original device', async () => {
    let finish = () => {}
    enableEsim.mockReturnValueOnce(
      new Promise<void>((resolve) => {
        finish = resolve
      }),
    )
    const wrapper = mountSection()
    const switches = wrapper.findAll('[role="switch"]')
    await switches[switches.length - 1].trigger('click')
    await buttonWithText(wrapper, 'actions.confirm').trigger('click')
    await wrapper.setProps({ modemId: 'modem-2' })
    await wrapper.setProps({ modemId: 'modem-1' })
    await buttonWithText(wrapper, 'actions.delete', 1).trigger('click')
    finish()
    await flushPromises()
    expect(wrapper.emitted('update:profiles')).toBeUndefined()
    expect(wrapper.emitted('success')).toBeUndefined()
    expect(wrapper.text()).toContain('modemDetail.confirm.delete')
  })

  it('starts a fresh assignment flow when the same profile is restored and deleted again', async () => {
    const wrapper = mountSection()
    for (let deletion = 1; deletion <= 2; deletion++) {
      await wrapper.setProps({ profiles: profiles.map((profile) => ({ ...profile })) })
      await buttonWithText(wrapper, 'actions.delete', 1).trigger('click')
      expect(wrapper.find('[data-testid="history-assignment"]').exists()).toBe(false)

      await buttonWithText(wrapper, 'actions.confirm').trigger('click')
      await flushPromises()
      expect(deleteEsim).toHaveBeenCalledTimes(deletion)
      expect(deleteEsim).toHaveBeenLastCalledWith('modem-1', 'default', 'iccid-inactive')
      expect(wrapper.get('[data-testid="history-assignment"]').text()).toBe('iccid-inactive')
      await wrapper.setProps({ profiles: [] })
    }
  })

  it.each([
    { name: '   ', error: 'modemDetail.validation.required' },
    { name: 'a'.repeat(65), error: 'modemDetail.validation.maxBytes' },
    { name: '中'.repeat(22), error: 'modemDetail.validation.maxBytes' },
  ])('rejects an invalid nickname: $name', async ({ name, error }) => {
    const wrapper = mountSection()
    await buttonWithText(wrapper, 'actions.rename').trigger('click')
    await flushPromises()

    await wrapper.get('input[name="name"]').setValue(name)
    await wrapper.get('form').trigger('submit')

    await vi.waitFor(() => {
      expect(wrapper.text()).toContain(error)
    })
    expect(updateEsimNickname).not.toHaveBeenCalled()
  })

  it('submits a trimmed nickname at the UTF-8 byte limit', async () => {
    const wrapper = mountSection()
    const nickname = '中'.repeat(21) + 'a'
    await buttonWithText(wrapper, 'actions.rename').trigger('click')
    await flushPromises()

    expect(wrapper.get<HTMLInputElement>('input[name="name"]').element.value).toBe('Active')
    await wrapper.get('input[name="name"]').setValue(' ' + nickname + ' ')
    await wrapper.get('form').trigger('submit')

    await vi.waitFor(() => {
      expect(updateEsimNickname).toHaveBeenCalledExactlyOnceWith(
        'modem-1',
        'default',
        'iccid-active',
        nickname,
      )
    })
  })

  it('keeps the rename target and dialog open while the request is pending', async () => {
    let completeRequest: (() => void) | undefined
    const request = new Promise<undefined>((resolve) => {
      completeRequest = () => resolve(undefined)
    })
    updateEsimNickname.mockReturnValueOnce(request)
    const items = profiles.map((profile) => ({ ...profile }))
    const wrapper = mountSection({ profiles: items }, true)
    await buttonWithText(wrapper, 'actions.rename').trigger('click')
    await flushPromises()

    await wrapper.get('input[name="name"]').setValue('New name')
    await wrapper.get('form').trigger('submit')
    await vi.waitFor(() => {
      expect(wrapper.get('button[type="submit"]').attributes('disabled')).toBeDefined()
    })
    expect(wrapper.get('input[name="name"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-slot="dialog-close"]').exists()).toBe(false)
    expect(
      wrapper.get('[role="dialog"] button[type="button"]').attributes('disabled'),
    ).toBeDefined()

    await wrapper.get('[role="dialog"]').trigger('keydown', { key: 'Escape' })
    await flushPromises()
    expect(wrapper.find('input[name="name"]').exists()).toBe(true)

    wrapper
      .get('[data-slot="dialog-overlay"]')
      .element.dispatchEvent(
        new PointerEvent('pointerdown', { bubbles: true, button: 0, pointerType: 'mouse' }),
      )
    await flushPromises()
    expect(wrapper.find('input[name="name"]').exists()).toBe(true)

    await buttonWithText(wrapper, 'actions.rename', 1).trigger('click')
    expect(wrapper.get<HTMLInputElement>('input[name="name"]').element.value).toBe('New name')

    const refreshed = [{ ...items[0], number: '+12025550123' }, items[1]]
    await wrapper.setProps({ profiles: refreshed })
    completeRequest?.()
    await flushPromises()
    expect(wrapper.find('input[name="name"]').exists()).toBe(false)
    const updated = [{ ...refreshed[0], name: 'New name', profileNickname: 'New name' }, items[1]]
    expect(wrapper.emitted('update:profiles')).toEqual([[updated]])
    expect(items[0].name).toBe('Active')
    expect(refreshed[0].name).toBe('Active')
    await wrapper.setProps({ profiles: updated })
    expect(wrapper.text()).toContain('New name')
    expect(updateEsimNickname).toHaveBeenCalledExactlyOnceWith(
      'modem-1',
      'default',
      'iccid-active',
      'New name',
    )

    await buttonWithText(wrapper, 'actions.rename', 1).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('input[name="name"]').element.value).toBe('Inactive')
    await wrapper.get('[data-slot="dialog-close"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('input[name="name"]').exists()).toBe(false)
  })

  it('allows retrying a rename after the request fails', async () => {
    const error = new Error('network unavailable')
    const log = vi.spyOn(console, 'error').mockImplementation(() => {})
    updateEsimNickname.mockRejectedValueOnce(error)
    const wrapper = mountSection({}, true)
    await buttonWithText(wrapper, 'actions.rename').trigger('click')
    await flushPromises()
    await wrapper.get('input[name="name"]').setValue('New name')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(log).toHaveBeenCalledWith('[EsimProfileSection] Failed to update nickname:', error)
    expect(wrapper.get('input[name="name"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.get('button[type="submit"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.find('[data-slot="dialog-close"]').exists()).toBe(true)

    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateEsimNickname).toHaveBeenCalledTimes(2)
    expect(wrapper.find('input[name="name"]').exists()).toBe(false)
  })

  it.each(['escape', 'outside', 'close'])(
    'dismisses and resets an idle rename via %s',
    async (action) => {
      const wrapper = mountSection({}, true)
      await buttonWithText(wrapper, 'actions.rename').trigger('click')
      await flushPromises()
      await wrapper.get('input[name="name"]').setValue('')
      await wrapper.get('input[name="name"]').trigger('blur')
      await vi.waitFor(() => {
        expect(wrapper.text()).toContain('modemDetail.validation.required')
      })

      if (action === 'escape') {
        await wrapper.get('[role="dialog"]').trigger('keydown', { key: 'Escape' })
      } else if (action === 'outside') {
        wrapper
          .get('[data-slot="dialog-overlay"]')
          .element.dispatchEvent(
            new PointerEvent('pointerdown', { bubbles: true, button: 0, pointerType: 'mouse' }),
          )
      } else {
        await wrapper.get('[data-slot="dialog-close"]').trigger('click')
      }
      await vi.waitFor(() => {
        expect(wrapper.find('input[name="name"]').exists()).toBe(false)
      })

      await buttonWithText(wrapper, 'actions.rename').trigger('click')
      await flushPromises()
      expect(wrapper.get<HTMLInputElement>('input[name="name"]').element.value).toBe('Active')
      expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    },
  )

  it('shows quick actions only for the active profile', () => {
    const wrapper = mountSection()

    expect(
      wrapper.findAll('button').filter((button) => button.text().includes('networkTitle')),
    ).toHaveLength(1)
    expect(
      wrapper.findAll('button').filter((button) => button.text().includes('wifiCallingTitle')),
    ).toHaveLength(1)
    expect(
      wrapper.findAll('button').filter((button) => button.text().includes('msisdnTitle')),
    ).toHaveLength(1)
    expect(
      wrapper.findAll('button').filter((button) => button.text().includes('actions.rename')),
    ).toHaveLength(2)
  })

  it('separates active profile quick action items', () => {
    const wrapper = mountSection()
    const menus = wrapper.findAllComponents({ name: 'DropdownMenu' })

    expect(menus[0].findAll('hr')).toHaveLength(7)
    expect(menus[1].findAll('hr')).toHaveLength(4)
  })

  it('shows Reminder for active and inactive profiles', () => {
    const wrapper = mountSection()

    expect(
      wrapper.findAll('button').filter((button) => button.text().includes('reminder.title')),
    ).toHaveLength(2)
  })

  it('emits network connect and disconnect toggles', async () => {
    const wrapper = mountSection({ internetConnected: false })

    await buttonWithText(wrapper, 'networkTitle').trigger('click')
    expect(wrapper.emitted('toggle-network')?.[0]?.[1]).toBe(true)

    await wrapper.setProps({ internetConnected: true })
    await buttonWithText(wrapper, 'networkTitle').trigger('click')
    expect(wrapper.emitted('toggle-network')?.[1]?.[1]).toBe(false)
  })

  it('emits Wi-Fi Calling connect and disconnect toggles', async () => {
    const wrapper = mountSection({ wifiCallingEnabled: true, wifiCallingConnected: false })

    await buttonWithText(wrapper, 'wifiCallingTitle').trigger('click')
    expect(wrapper.emitted('toggle-wifi-calling')?.[0]?.[1]).toBe(true)

    await wrapper.setProps({ wifiCallingEnabled: true, wifiCallingConnected: true })
    await buttonWithText(wrapper, 'wifiCallingTitle').trigger('click')
    expect(wrapper.emitted('toggle-wifi-calling')?.[1]?.[1]).toBe(false)
  })

  it('shows a loading state while Wi-Fi Calling is connecting or disconnecting', () => {
    const wrapper = mountSection({ wifiCallingBusy: true })
    const action = buttonWithText(wrapper, 'wifiCallingTitle')

    expect(action.attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="wifi-calling-quick-action-loading"]').exists()).toBe(true)
  })

  it('emits profile action menu open changes', () => {
    const wrapper = mountSection()
    const menus = wrapper.findAllComponents({ name: 'DropdownMenu' })

    menus[0].vm.$emit('update:open', true)

    expect(wrapper.emitted('profile-actions-open-change')?.[0]?.[0]).toMatchObject({
      id: 'active',
    })
    expect(wrapper.emitted('profile-actions-open-change')?.[0]?.[1]).toBe(true)
  })

  it('emits the phone number edit action for the active profile', async () => {
    const wrapper = mountSection()

    await buttonWithText(wrapper, 'msisdnTitle').trigger('click')

    expect(wrapper.emitted('edit-phone-number')?.[0]?.[0]).toMatchObject({
      id: 'active',
    })
  })

  it('opens the profile details dialog from the action menu', async () => {
    const wrapper = mountSection()

    const detailsActions = wrapper
      .findAll('button')
      .filter((button) => button.text().includes('actions.viewDetails'))
    expect(detailsActions).toHaveLength(2)

    await detailsActions[0].trigger('click')

    expect(wrapper.find('[data-testid="profile-details"]').text()).toContain('Carrier Active')
    expect(wrapper.find('[data-testid="profile-details"]').text()).toContain('Active Line')
    expect(wrapper.find('[data-testid="profile-details"]').text()).toContain('208')
  })

  it('shows SIM Application only for the enabled matching profile', async () => {
    const wrapper = mountSection({
      simApplicationAvailable: true,
      simApplicationProfileIccid: 'iccid-active',
    })

    const actions = wrapper
      .findAll('button')
      .filter((button) => button.text().includes('simApplication.title'))
    expect(actions).toHaveLength(1)

    await actions[0].trigger('click')

    expect(wrapper.emitted('open-sim-application')?.[0]?.[0]).toMatchObject({
      id: 'active',
    })
  })

  it('places SIM PIN immediately above SIM Application with separators', async () => {
    const wrapper = mountSection({
      simPinAvailable: true,
      simPinProfileIccid: 'iccid-active',
      simApplicationAvailable: true,
      simApplicationProfileIccid: 'iccid-active',
    })
    const menus = wrapper.findAllComponents({ name: 'DropdownMenu' })
    const pin = menus[0].findAll('button').find((button) => button.text() === 'simPin.title')
    expect(pin).toBeDefined()
    expect(pin?.element.previousElementSibling?.tagName).toBe('HR')
    expect(pin?.element.nextElementSibling?.tagName).toBe('HR')
    expect(pin?.element.nextElementSibling?.nextElementSibling?.textContent).toBe(
      'modemDetail.simApplication.title',
    )
    expect(menus[1].text()).not.toContain('simPin.title')
    await pin?.trigger('click')
    expect(wrapper.emitted('open-sim-pin')).toHaveLength(1)
  })
})
