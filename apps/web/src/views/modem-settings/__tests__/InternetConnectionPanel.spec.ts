import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'

import en from '@/i18n/locales/en'
import type { InternetConnectionResponse } from '@/types/internet'
import InternetConnectionPanel from '@/views/modem-settings/InternetConnectionPanel.vue'

const connection: InternetConnectionResponse = {
  status: 'connected',
  sessionId: 'session-1',
  apn: 'internet',
  ipType: 'ipv4v6',
  apnUsername: '',
  apnPassword: '',
  apnAuth: '',
  defaultRoute: true,
  proxyEnabled: false,
  alwaysOn: true,
  proxy: { enabled: false },
  interfaceName: 'wwan0',
  bearer: 1,
  ipv4Addresses: ['10.0.0.2/30'],
  ipv6Addresses: [],
  dns: ['1.1.1.1'],
  customDNS: ['1.1.1.1'],
  durationSeconds: 10,
  txBytes: 20,
  rxBytes: 30,
  routeMetric: 10,
}

const stubs = {
  Card: { template: '<section><slot /></section>' },
  CardContent: { template: '<div><slot /></div>' },
  CardHeader: { template: '<header><slot /></header>' },
  CardTitle: { template: '<h2><slot /></h2>' },
  Input: {
    props: ['id', 'modelValue', 'disabled', 'type'],
    emits: ['update:modelValue'],
    template:
      '<input :id="id" :type="type || \'text\'" :value="modelValue" :disabled="disabled" @input="$emit(\'update:modelValue\', $event.target.value)" />',
  },
  Label: { props: ['for'], template: '<label :for="$props.for"><slot /></label>' },
  Select: { template: '<div><slot /></div>' },
  SelectContent: { template: '<div><slot /></div>' },
  SelectItem: {
    props: ['value'],
    template: '<div :data-value="value"><slot /></div>',
  },
  SelectTrigger: { props: ['id'], template: '<button :id="id"><slot /></button>' },
  SelectValue: { template: '<span />' },
  Switch: {
    props: ['id', 'modelValue', 'disabled'],
    emits: ['update:modelValue'],
    template:
      '<input :id="id" type="checkbox" :checked="modelValue" :disabled="disabled" @change="$emit(\'update:modelValue\', $event.target.checked)" />',
  },
}

const mountPanel = () => {
  const i18n = createI18n({ legacy: false, locale: 'en', messages: { en } })
  return mount(InternetConnectionPanel, {
    props: {
      apn: 'internet',
      primaryProfile: { ipType: 'ipv4v6', apnUsername: '', apnPassword: '', apnAuth: '' },
      secondaryApn: '',
      dualDial: false,
      customDns: '1.1.1.1',
      defaultRoute: true,
      proxyEnabled: false,
      alwaysOn: true,
      connection,
      isLoading: false,
      isConnecting: false,
      isDisconnecting: false,
      isPreferencesUpdating: false,
      isConnected: true,
      canConnect: false,
    },
    global: { plugins: [i18n], stubs },
  })
}

describe('InternetConnectionPanel', () => {
  it('shows online interfaces in both cards and reports conflicts under the affected family', async () => {
    const panel = mountPanel()
    const primary = {
      apn: 'web',
      interfaceName: 'qmimux0',
      connected: true,
      ipv4Addresses: ['10.0.0.2/32'],
      ipv6Addresses: ['2001:db8::2/64'],
      rxBytes: 60,
      txBytes: 15,
    }
    const secondary = {
      ...primary,
      interfaceName: 'qmimux2',
      ipv4Addresses: ['10.0.1.2/32'],
      ipv6Addresses: ['2001:db8:1::2/64'],
    }
    const dualDial = { primary, secondary, ipv4: 'active', ipv6: 'hashConflict' } as const
    await panel.setProps({ connection: { ...connection, dualDial } })
    const list = 'qmimux0, qmimux2'
    const interfaceValues = () => panel.findAll('p, span').filter((el) => el.text() === list)
    const [top, details] = interfaceValues()
    expect(interfaceValues()).toHaveLength(2)
    expect(top.element.closest('section')).not.toBe(details.element.closest('section'))
    expect(details.element.closest('section')?.querySelector('h2')?.textContent).toBe(
      'IP Information',
    )
    expect(panel.text()).toContain('10.0.0.2/32, 10.0.1.2/32')
    const conflict = panel
      .findAll('p')
      .find((p) => p.text() === 'Custom or read-only multipath hash policy')
    expect(conflict?.element.parentElement?.textContent).toContain(
      '2001:db8::2/64, 2001:db8:1::2/64',
    )

    await panel.setProps({
      connection: {
        ...connection,
        dualDial: {
          ...dualDial,
          primary: { ...primary, ipv6Addresses: [] },
          secondary: { ...secondary, ipv4Addresses: [] },
          ipv4: 'unavailable',
          ipv6: 'unavailable',
        },
      },
    })
    expect(panel.text()).toContain(list)
    expect(panel.text()).toContain('10.0.0.2/32')
    expect(panel.text()).toContain('2001:db8:1::2/64')
    expect(panel.text()).not.toContain('Custom or read-only multipath hash policy')

    await panel.setProps({
      connection: {
        ...connection,
        dualDial: {
          ...dualDial,
          secondary: { ...secondary, connected: false },
          ipv6: 'unavailable',
        },
      },
    })
    expect(panel.text()).not.toContain('qmimux2')
    expect(panel.text()).not.toContain('10.0.1.2/32')
    expect(panel.text()).not.toContain('2001:db8:1::2/64')
    await panel.setProps({ connection: { ...connection, dualDial } })
    expect(interfaceValues()).toHaveLength(2)
  })

  it('shows all APN options immediately and groups custom DNS with connection preferences', () => {
    const wrapper = mountPanel()
    const apnCard = wrapper.get('#modem-internet-apn').element.closest('section')
    const dnsCard = wrapper.get('#modem-internet-custom-dns').element.closest('section')

    expect(apnCard?.querySelector('h2')?.textContent).toBe('APN')
    expect(wrapper.find('[role="tablist"]').exists()).toBe(false)
    for (const id of ['ip-type', 'apn-auth', 'apn-username', 'apn-password']) {
      const field = wrapper.get(`#modem-internet-${id}`)
      expect(field.isVisible()).toBe(true)
      expect(field.element.closest('section')).toBe(apnCard)
    }
    expect(dnsCard?.querySelector('h2')?.textContent).toBe('Connection Preferences')
  })

  it('switches between independent profiles in the same APN card', async () => {
    const panel = mountPanel()
    await panel.setProps({
      isConnected: false,
      connection: {
        ...connection,
        status: 'disconnected',
        dualDialSupported: true,
      },
    })
    const toggle = panel.get('#dual-dial')
    expect(toggle.element.closest('section')).toBe(
      panel.get('#modem-internet-custom-dns').element.closest('section'),
    )
    expect(panel.find('#modem-internet-secondary-apn').exists()).toBe(false)
    await toggle.setValue(true)
    expect(panel.emitted('update:dualDial')).toEqual([[true]])
    expect(panel.emitted('update-preferences')).toBeUndefined()
    await panel.setProps({
      dualDial: true,
      secondaryApn: 'internet',
      secondaryProfile: {
        ipType: 'ipv6',
        apnAuth: 'chap',
        apnUsername: 'second',
        apnPassword: 'secret',
      },
    })
    const tabs = panel.get('[role="tablist"]').findAll('[role="tab"]')
    expect(tabs).toHaveLength(2)
    const [primaryTab, secondaryTab] = tabs
    expect(primaryTab.text()).toMatch(/primary/i)
    expect(secondaryTab.text()).toMatch(/secondary/i)
    expect(secondaryTab.attributes('aria-selected')).toBe('true')
    const field = panel.get<HTMLInputElement>('#modem-internet-secondary-apn')
    const apnCard = field.element.closest('section')
    expect(apnCard?.querySelector('h2')?.textContent).toBe('APN')
    expect(field.element.value).toBe('internet')
    expect(field.element.required).toBe(true)
    expect(field.attributes('placeholder')).toBe('Enter the secondary APN')
    for (const id of ['ip-type', 'apn-auth', 'apn-username', 'apn-password']) {
      expect(panel.get(`#modem-internet-secondary-${id}`).element.closest('section')).toBe(
        field.element.closest('section'),
      )
    }
    await panel.get('#modem-internet-secondary-apn-password').setValue('')
    expect(panel.emitted('update:secondaryProfile')).toEqual([
      [{ ipType: 'ipv6', apnAuth: 'chap', apnUsername: 'second', apnPassword: '' }],
    ])
    expect(panel.emitted('update:primaryProfile')).toBeUndefined()
    await field.setValue('second.apn')
    expect(panel.emitted('update:secondaryApn')).toEqual([['second.apn']])
    expect(panel.emitted('update:apn')).toBeUndefined()
    await panel.setProps({ secondaryApn: 'second.apn' })
    await primaryTab.trigger('mousedown', { button: 0 })
    const primaryField = panel.get<HTMLInputElement>('#modem-internet-apn')
    expect(primaryField.element.closest('section')).toBe(apnCard)
    expect(primaryField.element.value).toBe('internet')
    expect(primaryField.element.required).toBe(false)
    expect(panel.get<HTMLInputElement>('#modem-internet-apn-username').element.value).toBe('')
    await panel.setProps({ isConnected: true })
    expect(primaryField.element.disabled).toBe(true)
    await secondaryTab.trigger('keydown', { key: 'Enter' })
    const readOnlyField = panel.get<HTMLInputElement>('#modem-internet-secondary-apn')
    expect(readOnlyField.element.value).toBe('second.apn')
    expect(readOnlyField.element.disabled).toBe(true)
    expect(toggle.attributes('disabled')).toBeDefined()
    await panel.setProps({ isConnected: false, dualDial: false })
    expect(panel.find('[role="tablist"]').exists()).toBe(false)
    expect(panel.get<HTMLInputElement>('#modem-internet-apn').element.value).toBe('internet')
  })

  it('only offers authentication modes supported by the direct backends', () => {
    const wrapper = mountPanel()

    expect(wrapper.find('[data-value="pap|chap"]').exists()).toBe(true)
    expect(wrapper.find('[data-value="mschapv2"]').exists()).toBe(true)
    expect(wrapper.find('[data-value="mschap"]').exists()).toBe(false)
    expect(wrapper.find('[data-value="eap"]').exists()).toBe(false)
  })

  it('keeps APN locked while allowing connected preferences to update', async () => {
    const wrapper = mountPanel()

    expect(wrapper.get('#modem-internet-apn').attributes('disabled')).toBeDefined()
    expect(wrapper.get('#modem-internet-default-route').attributes('disabled')).toBeUndefined()

    await wrapper.get('#modem-internet-default-route').setValue(false)

    expect(wrapper.emitted('update-preferences')).toEqual([
      [{ defaultRoute: false, proxyEnabled: false, alwaysOn: true }],
    ])
  })

  it('submits custom DNS and sends an empty array when cleared', async () => {
    const wrapper = mountPanel()
    await wrapper.setProps({ customDns: '9.9.9.9，2001:db8::53' })
    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'Save DNS')
      ?.trigger('click')
    await wrapper.setProps({ customDns: '' })
    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'Save DNS')
      ?.trigger('click')

    expect(wrapper.emitted('update-preferences')).toEqual([
      [
        {
          defaultRoute: true,
          proxyEnabled: false,
          alwaysOn: true,
          customDNS: ['9.9.9.9', '2001:db8::53'],
        },
      ],
      [{ defaultRoute: true, proxyEnabled: false, alwaysOn: true, customDNS: [] }],
    ])
  })
})
