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
      ipType: 'ipv4v6',
      apnUsername: '',
      apnPassword: '',
      apnAuth: 'default',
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
  it('shows all APN options immediately and groups custom DNS with connection preferences', () => {
    const wrapper = mountPanel()
    const apnCard = wrapper.get('#modem-internet-apn').element.closest('section')
    const dnsCard = wrapper.get('#modem-internet-custom-dns').element.closest('section')

    expect(apnCard?.querySelector('h2')?.textContent).toBe('APN')
    for (const id of ['ip-type', 'apn-auth', 'apn-username', 'apn-password']) {
      const field = wrapper.get(`#modem-internet-${id}`)
      expect(field.isVisible()).toBe(true)
      expect(field.element.closest('section')).toBe(apnCard)
    }
    expect(dnsCard?.querySelector('h2')?.textContent).toBe('Connection Preferences')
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
