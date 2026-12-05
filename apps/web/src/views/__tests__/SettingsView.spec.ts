import { defineComponent, nextTick, ref, type Ref } from 'vue'
import { createPinia } from 'pinia'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter, RouterView, type Router } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import SettingsKeyValueField from '@/components/settings/SettingsKeyValueField.vue'
import SettingsLayout from '@/layouts/SettingsLayout.vue'
import type {
  CreateSettingsChannel,
  SettingsAuth,
  SettingsChannelInput,
  SettingsResponse,
  SettingsValues,
} from '@/types/settings'
import SettingsAuthView from '@/views/SettingsAuthView.vue'
import SettingsNotificationsView from '@/views/SettingsNotificationsView.vue'
import SettingsProxyView from '@/views/SettingsProxyView.vue'
import SettingsView from '@/views/SettingsView.vue'
import SettingsWebPushView from '@/views/SettingsWebPushView.vue'

const api = vi.hoisted(() => ({
  getSettings: vi.fn(),
  testAuth: vi.fn(),
  createOIDCTest: vi.fn(),
  getOIDCTest: vi.fn(),
  testCloudflareAccess: vi.fn(),
  updateAuth: vi.fn(),
  updateProxy: vi.fn(),
  createNotificationChannel: vi.fn(),
  updateNotificationChannel: vi.fn(),
  setNotificationChannelEnabled: vi.fn(),
  deleteNotificationChannel: vi.fn(),
  updateNotifications: vi.fn(),
}))

const toast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
  warning: vi.fn(),
}))

let testLocationProtocol = 'https:'

vi.mock('@/apis/settings', () => ({
  useSettingsApi: () => api,
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key,
    te: (key: string) => !key.includes('missing'),
  }),
}))

vi.mock('vue-sonner', () => ({
  toast,
}))

const clone = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T
type SettingsApiResult = { data: Ref<SettingsResponse | undefined> }

const values = (): SettingsValues => ({
  auth: {
    otpChannels: [],
    mode: 'otp',

    oidcIssuer: '',
    oidcClientId: '',
    oidcClientSecret: '',
    oidcAllowedSubjects: [],
    accessTeamDomain: '',
    accessAudience: '',
    accessAllowedSubjects: [],
    sessionMaxDays: 30,
  },
  notifications: { channels: [] },
  proxy: {
    listenAddress: '127.0.0.1',
    httpPort: 8080,
    socks5Port: 1080,
    password: '',
  },
  channels: {
    telegram: {
      type: 'telegram',
      name: 'Telegram',
      enabled: true,
      botToken: 'secret',
      recipients: ['10001'],
      headers: {
        Authorization: 'Bearer token',
      },
    },
  },
})

const response = (): SettingsResponse => ({
  schema: {
    auth: [
      {
        key: 'otpChannels',
        label: 'Auth providers',
        control: 'channelList',
      },
      {
        key: 'sessionMaxDays',
        label: 'Token validity',
        control: 'number',
        min: 1,
        max: 180,
      },
    ],
    proxy: [
      {
        key: 'httpPort',
        label: 'HTTP port',
        control: 'number',
      },
    ],
    channels: [
      {
        key: 'telegram',
        label: 'Telegram',
        description: 'Telegram notifications',
        fields: [
          {
            key: 'botToken',
            label: 'Bot token',
            control: 'password',
          },
          {
            key: 'recipients',
            label: 'Recipients',
            control: 'list',
          },
          {
            key: 'headers',
            label: 'Headers',
            control: 'keyValue',
          },
        ],
      },
      {
        key: 'email',
        label: 'Email',
        description: 'Email notifications',
        fields: [
          {
            key: 'smtpHost',
            label: 'SMTP host',
            control: 'text',
          },
          {
            key: 'smtpPort',
            label: 'SMTP port',
            control: 'number',
          },
          {
            key: 'smtpUsername',
            label: 'SMTP username',
            control: 'text',
          },
          {
            key: 'smtpPassword',
            label: 'SMTP password',
            control: 'password',
          },
          {
            key: 'from',
            label: 'From',
            control: 'text',
          },
          {
            key: 'recipients',
            label: 'Recipients',
            control: 'list',
          },
          {
            key: 'tlsPolicy',
            label: 'TLS policy',
            control: 'select',
            options: [
              { label: 'Required', value: 'required' },
              { label: 'Opportunistic', value: 'opportunistic' },
              { label: 'None', value: 'none' },
            ],
          },
          {
            key: 'ssl',
            label: 'SSL',
            control: 'switch',
          },
        ],
      },
    ],
  },
  values: values(),
})

const stubs = {
  Dialog: { props: ['open'], template: '<div v-if="open"><slot /></div>' },
  DialogContent: { template: '<div><slot /></div>' },
  DialogTitle: { template: '<div><slot /></div>' },
  DialogDescription: { template: '<div><slot /></div>' },
  AlertDialog: { props: ['open'], template: '<div v-if="open"><slot /></div>' },
  AlertDialogContent: { template: '<div><slot /></div>' },
  AlertDialogTitle: { template: '<div><slot /></div>' },
  AlertDialogDescription: { template: '<div><slot /></div>' },
  AlertDialogCancel: { template: '<button type="button"><slot /></button>' },
  Checkbox: {
    props: ['disabled', 'id', 'modelValue'],
    emits: ['update:model-value'],
    template:
      '<button :id="id" type="button" role="checkbox" :aria-checked="modelValue" :disabled="disabled" @click="$emit(\'update:model-value\', !modelValue)" />',
  },
  Input: {
    props: ['disabled', 'id', 'modelValue', 'type'],
    emits: ['update:model-value'],
    template:
      '<input :id="id" :type="type || \'text\'" :value="modelValue" :disabled="disabled" @input="$emit(\'update:model-value\', $event.target.value)" />',
  },
  Label: {
    props: ['for'],
    template: '<label :for="$props.for"><slot /></label>',
  },
  Spinner: {
    template: '<span />',
  },
  Switch: {
    props: ['disabled', 'id', 'modelValue'],
    emits: ['update:model-value'],
    template:
      '<button :id="id" type="button" role="switch" :aria-checked="modelValue" :disabled="disabled" @click="$emit(\'update:model-value\', !modelValue)" />',
  },
  TagsInput: {
    props: ['delimiter', 'disabled', 'id', 'modelValue'],
    emits: ['update:model-value'],
    template:
      '<div :id="id" role="listbox"><button type="button" class="tags-input-add" @click="$emit(\'update:model-value\', [...(modelValue || []), \'10002\'])" /><slot /></div>',
  },
  TagsInputInput: {
    props: ['placeholder'],
    template: '<input :placeholder="placeholder" />',
  },
  TagsInputItem: {
    props: ['value'],
    template: '<span role="option"><slot />{{ value }}</span>',
  },
  TagsInputItemDelete: {
    template: '<button type="button" />',
  },
  TagsInputItemText: {
    template: '<span />',
  },
}

const Root = defineComponent({
  components: { RouterView },
  template: '<RouterView />',
})

const createSettingsRouter = () =>
  createRouter({
    history: createMemoryHistory(),
    routes: [
      {
        path: '/',
        name: 'home',
        component: { template: '<div>Home</div>' },
      },
      {
        path: '/settings',
        component: SettingsLayout,
        children: [
          { path: '', name: 'settings', component: SettingsView },
          {
            path: 'updates',
            name: 'settings-updates',
            component: { template: '<div>Updates</div>' },
          },
          {
            path: 'mcp',
            name: 'settings-mcp',
            component: { template: '<div>MCP</div>' },
          },
          { path: 'auth', name: 'settings-auth', component: SettingsAuthView },
          { path: 'proxy', name: 'settings-proxy', component: SettingsProxyView },
          {
            path: 'web-push',
            name: 'settings-web-push',
            component: SettingsWebPushView,
          },
          {
            path: 'notifications',
            name: 'settings-notifications',
            component: SettingsNotificationsView,
          },
        ],
      },
    ],
  })

const mountSettings = async (path: string, settings = response()) => {
  api.getSettings.mockResolvedValue({ data: ref<SettingsResponse>(clone(settings)) })
  api.testAuth.mockResolvedValue({ data: ref<void>() })
  api.createOIDCTest.mockResolvedValue({
    data: ref({
      id: 'oidc-test',
      authorizationUrl: `${window.location.origin}/api/v1/settings/auth-tests/oidc/oidc-test/browser`,
      expiresAt: new Date(Date.now() + 60_000).toISOString(),
    }),
  })
  api.getOIDCTest.mockResolvedValue({
    data: ref({ status: 'succeeded', subject: 'owner' }),
  })
  api.testCloudflareAccess.mockResolvedValue({
    data: ref({ status: 'succeeded', subject: 'owner' }),
  })
  api.updateNotifications.mockImplementation(async (payload: SettingsValues['notifications']) => {
    const updated = clone(settings)
    updated.values.notifications = clone(payload)
    return { data: ref<SettingsResponse>(updated) }
  })
  api.updateAuth.mockImplementation(async (payload: SettingsValues['auth']) => {
    const updated = clone(settings)
    updated.values.auth = clone(payload)
    return { data: ref<SettingsResponse>(updated) }
  })
  api.updateProxy.mockImplementation(async (payload: SettingsValues['proxy']) => {
    const updated = clone(settings)
    updated.values.proxy = clone(payload)
    return { data: ref<SettingsResponse>(updated) }
  })
  const updated = clone(settings)
  const savedChannels = () => ({ data: ref<SettingsResponse>(clone(updated)) })
  api.createNotificationChannel.mockImplementation(async (payload: CreateSettingsChannel) => {
    const id = `Channel-${Object.keys(updated.values.channels).length + 1}`
    updated.values.channels[id] = { ...clone(payload), enabled: true }
    return savedChannels()
  })
  api.updateNotificationChannel.mockImplementation(
    async (id: string, payload: SettingsChannelInput) => {
      const stored = updated.values.channels[id]
      if (stored)
        updated.values.channels[id] = {
          ...clone(payload),
          type: stored.type,
          enabled: stored.enabled,
        }
      return savedChannels()
    },
  )
  api.setNotificationChannelEnabled.mockImplementation(async (id: string, enabled: boolean) => {
    const stored = updated.values.channels[id]
    if (stored) stored.enabled = enabled
    return savedChannels()
  })
  api.deleteNotificationChannel.mockImplementation(async (id: string) => {
    delete updated.values.channels[id]
    updated.values.auth.otpChannels = updated.values.auth.otpChannels.filter((key) => key !== id)
    updated.values.notifications.channels = updated.values.notifications.channels.filter(
      (key) => key !== id,
    )
    return savedChannels()
  })

  const router = createSettingsRouter()
  await router.push(path)
  await router.isReady()

  const wrapper = mount(Root, {
    global: {
      plugins: [createPinia(), router],
      stubs,
    },
  })
  await flushPromises()
  return { wrapper, router }
}

const save = async (wrapper: ReturnType<typeof mount>) => {
  const saveButton = wrapper
    .findAll('button')
    .find((button) => button.text().includes('settings.save'))
  expect(saveButton).toBeDefined()
  await saveButton?.trigger('click')
  await flushPromises()
}

const navigate = async (router: Router, path: string) => {
  await router.push(path)
  await flushPromises()
}

const selectChannelType = async (wrapper: ReturnType<typeof mount>, label: string) => {
  await wrapper.get('#settings-channel-type').trigger('keydown', { key: 'Enter' })
  await flushPromises()
  const option = Array.from(
    document.querySelectorAll('[data-slot="select-content"] [role="option"]'),
  ).find((item) => item.textContent?.trim() === label)
  expect(option).toBeDefined()
  option?.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  await flushPromises()
}

describe('Settings routes', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    testLocationProtocol = 'https:'
    vi.spyOn(window, 'location', 'get').mockImplementation(
      () =>
        ({
          protocol: testLocationProtocol,
          origin: 'https://localhost:3000',
        }) as Location,
    )
  })

  afterEach(() => {
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('renders six category cards with direct module routes', async () => {
    const { wrapper } = await mountSettings('/settings')
    const hrefs = wrapper
      .findAll('main a')
      .map((link) => link.attributes('href'))
      .filter((href): href is string => href?.startsWith('/settings/') === true)

    expect(hrefs).toEqual([
      '/settings/auth',
      '/settings/proxy',
      '/settings/web-push',
      '/settings/notifications',
      '/settings/mcp',
      '/settings/updates',
    ])
    expect(wrapper.text()).toContain('settings.authTitle')
    expect(wrapper.text()).toContain('settings.notificationTitle')
  })

  it('renders one top-level Back link and marks the active desktop module', async () => {
    const { wrapper } = await mountSettings('/settings/notifications')

    expect(wrapper.findAll('aside nav a').map((link) => link.attributes('href'))).toEqual([
      '/settings/auth',
      '/settings/proxy',
      '/settings/web-push',
      '/settings/notifications',
      '/settings/mcp',
      '/settings/updates',
    ])
    expect(wrapper.get('aside a[aria-current="page"]').attributes('href')).toBe(
      '/settings/notifications',
    )
    expect(wrapper.get('aside a[aria-label="settings.backToDevices"]').attributes('href')).toBe('/')
    expect(wrapper.get('a[href="/settings"]').text()).toContain('settings.back')
    expect(wrapper.find('main a[href="/settings"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="settings-nav-description-auth"]').classes()).toContain(
      'whitespace-normal',
    )
  })

  it('keeps unsaved edits while navigating and saves each module independently', async () => {
    const { wrapper, router } = await mountSettings('/settings/auth')

    await wrapper.get('#settings-auth-sessionMaxDays').setValue('45')
    await navigate(router, '/settings/proxy')
    await wrapper.get('#settings-proxy-httpPort').setValue('9090')
    await save(wrapper)

    expect(api.updateProxy).toHaveBeenCalledWith(expect.objectContaining({ httpPort: 9090 }))
    expect(api.updateAuth).not.toHaveBeenCalled()

    await navigate(router, '/settings/auth')
    expect((wrapper.get('#settings-auth-sessionMaxDays').element as HTMLInputElement).value).toBe(
      '45',
    )
    await save(wrapper)

    expect(api.updateAuth).toHaveBeenCalledWith(expect.objectContaining({ sessionMaxDays: 45 }))
  })

  it('renders schema fields and saves selected auth providers', async () => {
    const { wrapper } = await mountSettings('/settings/auth')

    const tokenValidity = wrapper.get('#settings-auth-sessionMaxDays')
    expect((tokenValidity.element as HTMLInputElement).value).toBe('30')
    expect(tokenValidity.attributes('min')).toBe('1')
    expect(tokenValidity.attributes('max')).toBe('180')
    await tokenValidity.setValue('90')
    const authProvider = wrapper.get('[role="checkbox"]')
    expect(authProvider.attributes('aria-checked')).toBe('false')
    await authProvider.trigger('click')
    await save(wrapper)

    expect(api.updateAuth.mock.calls[0]?.[0].otpChannels).toEqual(['telegram'])
    expect(api.updateAuth.mock.calls[0]?.[0].sessionMaxDays).toBe(90)
  })

  it('renders the responsive auth test action above save', async () => {
    const { wrapper, router } = await mountSettings('/settings/auth')

    expect(wrapper.find('main header button').exists()).toBe(false)
    const authActions = wrapper.get('.fixed.inset-x-0.bottom-0')
    expect(authActions.classes()).toContain('lg:static')
    expect(authActions.findAll('button').map((button) => button.text())).toEqual([
      'settings.test',
      'settings.save',
    ])

    await navigate(router, '/settings/proxy')

    expect(wrapper.find('main header button').exists()).toBe(false)
    expect(wrapper.find('main [data-slot="card"] + button').text()).toContain('settings.save')
    expect(wrapper.find('.fixed.inset-x-0.bottom-0 button').text()).toContain('settings.save')
  })

  it('tests selected authentication providers without saving', async () => {
    const { wrapper } = await mountSettings('/settings/auth')

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    expect(testButton).toBeDefined()
    expect(testButton?.attributes('disabled')).toBeDefined()

    await wrapper.get('[role="checkbox"]').trigger('click')
    expect(testButton?.attributes('disabled')).toBeUndefined()
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.testAuth).toHaveBeenCalledWith({ channels: ['telegram'] })
    expect(api.updateAuth).not.toHaveBeenCalled()
    expect(toast.success).toHaveBeenCalledWith('settings.authTestOTPSuccess')
  })

  it('tests OIDC in a popup without saving or changing the session', async () => {
    const popup = {
      opener: {},
      closed: false,
      close: vi.fn(),
      location: { replace: vi.fn() },
    } as unknown as Window
    vi.spyOn(window, 'open').mockReturnValue(popup)
    const settings = response()
    settings.values.auth = {
      ...settings.values.auth,
      mode: 'oidc',
      oidcIssuer: 'https://issuer.example',
      oidcClientId: 'client',
      oidcAllowedSubjects: ['owner'],
    }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.createOIDCTest).toHaveBeenCalledWith({
      client: 'web',
      basePath: '',
      state: '',
      auth: expect.objectContaining({ mode: 'oidc', oidcIssuer: 'https://issuer.example' }),
    })
    expect(popup.location.replace).toHaveBeenCalledWith(
      `${window.location.origin}/api/v1/settings/auth-tests/oidc/oidc-test/browser`,
    )
    expect(api.getOIDCTest).toHaveBeenCalledWith('oidc-test')
    expect(api.updateAuth).not.toHaveBeenCalled()
    expect(toast.success).toHaveBeenCalledWith('settings.authTestOIDCSuccess')
    expect(popup.close).toHaveBeenCalled()
  })

  it('reports Cloudflare Access test failures without saving', async () => {
    api.testCloudflareAccess.mockResolvedValueOnce({
      data: ref({ status: 'failed', reason: 'subject_not_allowed', subject: 'stranger' }),
    })
    const settings = response()
    settings.values.auth = {
      ...settings.values.auth,
      mode: 'cloudflare_access',
      accessTeamDomain: 'https://team.cloudflareaccess.com',
      accessAudience: 'aud',
      accessAllowedSubjects: ['owner'],
    }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.testCloudflareAccess).toHaveBeenCalledWith(
      expect.objectContaining({
        mode: 'cloudflare_access',
        accessTeamDomain: 'https://team.cloudflareaccess.com',
      }),
    )
    expect(api.updateAuth).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith('settings.authTestSubjectNotAllowed')
  })

  it('reports a blocked OIDC test popup', async () => {
    vi.spyOn(window, 'open').mockReturnValue(null)
    const settings = response()
    settings.values.auth = { ...settings.values.auth, mode: 'oidc' }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.createOIDCTest).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith('settings.authTestPopupBlocked')
  })

  it('requires HTTPS before starting an OIDC test', async () => {
    testLocationProtocol = 'http:'
    const settings = response()
    settings.values.auth = { ...settings.values.auth, mode: 'oidc' }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.createOIDCTest).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith('settings.authTestHTTPSRequired')
  })

  it('reports local OIDC test failures instead of swallowing them', async () => {
    const popup = {
      opener: {},
      closed: false,
      close: vi.fn(),
      location: { replace: vi.fn() },
    } as unknown as Window
    vi.spyOn(window, 'open').mockReturnValue(popup)
    api.createOIDCTest.mockRejectedValueOnce(new Error('invalid response'))
    const settings = response()
    settings.values.auth = { ...settings.values.auth, mode: 'oidc' }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('settings.authTestFailed')
  })

  it('reports an OIDC test failure returned by the status endpoint', async () => {
    const popup = {
      opener: {},
      closed: false,
      close: vi.fn(),
      location: { replace: vi.fn() },
    } as unknown as Window
    vi.spyOn(window, 'open').mockReturnValue(popup)
    api.getOIDCTest.mockResolvedValueOnce({
      data: ref({ status: 'failed', reason: 'discovery_failed' }),
    })
    const settings = response()
    settings.values.auth = { ...settings.values.auth, mode: 'oidc' }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.getOIDCTest).toHaveBeenCalledWith('oidc-test')
    expect(api.updateAuth).not.toHaveBeenCalled()
    expect(toast.error).toHaveBeenCalledWith('settings.authTestOIDCDiscoveryFailed')
  })

  it('stops waiting when the OIDC test window is closed', async () => {
    const popupState = {
      opener: {},
      closed: false,
      close: vi.fn(),
      location: { replace: vi.fn() },
    }
    const popup = popupState as unknown as Window
    vi.spyOn(window, 'open').mockReturnValue(popup)
    api.getOIDCTest.mockImplementationOnce(async () => {
      popupState.closed = true
      return {
        data: ref({ status: 'pending', expiresAt: new Date(Date.now() + 60_000).toISOString() }),
      }
    })
    const settings = response()
    settings.values.auth = { ...settings.values.auth, mode: 'oidc' }
    const { wrapper } = await mountSettings('/settings/auth', settings)

    const testButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('settings.test'))
    await testButton?.trigger('click')
    await flushPromises()

    expect(api.getOIDCTest).toHaveBeenCalledTimes(1)
    expect(toast.error).toHaveBeenCalledWith('settings.authTestCancelled')
  })

  it('blocks repeated actions while testing authentication providers', async () => {
    let resolveTest: (() => void) | undefined
    api.testAuth.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveTest = () => resolve({ data: ref<void>() })
        }),
    )
    const { wrapper } = await mountSettings('/settings/auth')
    await wrapper.get('[role="checkbox"]').trigger('click')

    const buttons = () => wrapper.findAll('button')
    const testButton = buttons().find((button) => button.text().includes('settings.test'))
    const saveButton = buttons().find((button) => button.text().includes('settings.save'))
    await testButton?.trigger('click')
    await nextTick()

    expect(testButton?.attributes('disabled')).toBeDefined()
    expect(saveButton?.attributes('disabled')).toBeDefined()
    expect(wrapper.get('[role="checkbox"]').attributes('disabled')).toBeDefined()
    await testButton?.trigger('click')
    expect(api.testAuth).toHaveBeenCalledTimes(1)

    resolveTest?.()
    await flushPromises()
    expect(testButton?.attributes('disabled')).toBeUndefined()
  })

  it('renders localized schema text and unsupported controls explicitly', async () => {
    const settings = response()
    settings.schema.auth[0] = {
      ...settings.schema.auth[0]!,
      label: 'settings.schema.auth.otpChannels',
      description: 'settings.schema.auth.sessionMaxDaysDescription',
    }
    settings.schema.auth[1] = {
      key: 'sessionMaxDays',
      label: 'Session days',
      control: 'unsupported' as never,
    }

    const { wrapper } = await mountSettings('/settings/auth', settings)

    expect(wrapper.text()).toContain('settings.schema.auth.otpChannels')
    expect(wrapper.text()).toContain('settings.schema.auth.sessionMaxDaysDescription')
    expect(wrapper.text()).toContain('Unsupported control: unsupported')
    expect(wrapper.find('input#settings-auth-sessionMaxDays').exists()).toBe(false)
  })

  it.each<SettingsAuth['mode']>(['none', 'otp', 'oidc', 'cloudflare_access'])(
    'shows only configuration fields for %s',
    async (mode) => {
      const settings = response()
      settings.values.auth.mode = mode
      settings.schema.auth.push(
        { key: 'oidcIssuer', label: 'OIDC issuer', control: 'text' },
        { key: 'accessTeamDomain', label: 'Access team URL', control: 'text' },
        { key: 'accessAudience', label: 'Access application AUD', control: 'text' },
      )
      const { wrapper } = await mountSettings('/settings/auth', settings)

      expect(wrapper.find('#settings-auth-sessionMaxDays').exists()).toBe(mode === 'otp')
      expect(wrapper.find('[role="checkbox"]').exists()).toBe(mode === 'otp')
      expect(wrapper.find('#settings-auth-oidcIssuer').exists()).toBe(mode === 'oidc')
      expect(wrapper.findAll('button').some((button) => button.text() === 'settings.test')).toBe(
        ['otp', 'oidc', 'cloudflare_access'].includes(mode),
      )
      for (const key of ['accessTeamDomain', 'accessAudience']) {
        expect(wrapper.find(`#settings-auth-${key}`).exists()).toBe(mode === 'cloudflare_access')
      }
    },
  )
})

describe('Settings notifications', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('lists saved instances and allows another instance of the same type', async () => {
    const { wrapper, router } = await mountSettings('/settings/notifications')
    expect(wrapper.findAll('[data-channel]')).toHaveLength(1)
    expect(wrapper.find('[data-channel="email"]').exists()).toBe(false)
    await wrapper.get('#settings-add-channel').trigger('click')
    const channelType = wrapper.get<HTMLButtonElement>('#settings-channel-type')
    expect(channelType.attributes('role')).toBe('combobox')
    expect(wrapper.get<HTMLButtonElement>('#settings-channel-save').element.disabled).toBe(true)
    await selectChannelType(wrapper, 'Email')
    expect(wrapper.find('#settings-channel-smtpHost').exists()).toBe(true)
    expect(wrapper.get('#settings-channel-tlsPolicy').attributes('role')).toBe('combobox')
    expect(wrapper.find('#settings-channel-botToken').exists()).toBe(false)

    await wrapper.get('#settings-channel-smtpHost').setValue('mail.example')
    await selectChannelType(wrapper, 'Telegram')
    expect(wrapper.find('#settings-channel-smtpHost').exists()).toBe(false)
    await wrapper.get('#settings-channel-name').setValue('Second bot')
    await wrapper.get('#settings-channel-botToken').setValue('second-token')
    await wrapper.get('.tags-input-add').trigger('click')
    expect(api.createNotificationChannel).not.toHaveBeenCalled()
    expect(wrapper.findAll('[data-channel]')).toHaveLength(1)

    await wrapper.get('#settings-channel-save').trigger('click')
    await flushPromises()
    expect(api.createNotificationChannel).toHaveBeenCalledWith({
      type: 'telegram',
      name: 'Second bot',
      botToken: 'second-token',
      recipients: ['10002'],
    })
    expect(wrapper.findAll('[data-channel]')).toHaveLength(2)
    expect(
      wrapper.get('#settings-notifications-channels-Channel-2').attributes('aria-checked'),
    ).toBe('false')
    expect(api.updateNotifications).not.toHaveBeenCalled()

    await navigate(router, '/settings/auth')
    expect(wrapper.get('#settings-auth-otpChannels-Channel-2').attributes('aria-checked')).toBe(
      'false',
    )
    expect(api.updateAuth).not.toHaveBeenCalled()
  })

  it('discards an unsaved channel when cancelled', async () => {
    const settings = response()
    settings.values.channels = {}
    const { wrapper } = await mountSettings('/settings/notifications', settings)
    expect(wrapper.text()).toContain('settings.channelsEmpty')
    await wrapper.get('#settings-add-channel').trigger('click')
    await selectChannelType(wrapper, 'Email')
    await wrapper.get('#settings-channel-smtpHost').setValue('mail.example')
    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'settings.cancel')
      ?.trigger('click')
    expect(wrapper.find('#settings-channel-smtpHost').exists()).toBe(false)
    expect(wrapper.find('[data-channel]').exists()).toBe(false)
    expect(api.createNotificationChannel).not.toHaveBeenCalled()
  })

  it('saves notification selection independently and permits clearing all business destinations', async () => {
    const settings = response()
    settings.values.auth.otpChannels = ['telegram']
    const { wrapper, router } = await mountSettings('/settings/notifications', settings)

    await wrapper.get('#settings-notifications-channels-telegram').trigger('click')
    expect(api.updateNotifications).not.toHaveBeenCalled()
    await wrapper.get('#settings-notifications-save').trigger('click')
    await flushPromises()

    expect(api.updateNotifications).toHaveBeenLastCalledWith({ channels: ['telegram'] })
    expect(toast.success).toHaveBeenCalledWith('settings.saveSuccess')
    expect(api.updateAuth).not.toHaveBeenCalled()
    expect(api.updateNotificationChannel).not.toHaveBeenCalled()

    await wrapper.get('#settings-notifications-channels-telegram').trigger('click')
    await wrapper.get('#settings-notifications-save').trigger('click')
    await flushPromises()
    expect(api.updateNotifications).toHaveBeenLastCalledWith({ channels: [] })

    await navigate(router, '/settings/auth')
    expect(wrapper.get('#settings-auth-otpChannels-telegram').attributes('aria-checked')).toBe(
      'true',
    )
  })

  it('keeps notification selections after an unsuccessful save and releases the saving state', async () => {
    const { wrapper } = await mountSettings('/settings/notifications')
    let resolveSave: ((value: SettingsApiResult) => void) | undefined
    api.updateNotifications.mockImplementationOnce(
      () =>
        new Promise<SettingsApiResult>((resolve) => {
          resolveSave = resolve
        }),
    )
    await wrapper.get('#settings-notifications-channels-telegram').trigger('click')
    await wrapper.get('#settings-notifications-save').trigger('click')
    expect(
      wrapper.get('#settings-notifications-channels-telegram').attributes('disabled'),
    ).toBeDefined()
    expect(wrapper.get('#settings-add-channel').attributes('disabled')).toBeDefined()
    expect(toast.success).not.toHaveBeenCalled()

    resolveSave?.({ data: ref(undefined) })
    await flushPromises()
    expect(
      wrapper.get('#settings-notifications-channels-telegram').attributes('aria-checked'),
    ).toBe('true')
    expect(wrapper.get('#settings-notifications-save').attributes('disabled')).toBeUndefined()
    expect(wrapper.get('#settings-add-channel').attributes('disabled')).toBeUndefined()
    expect(toast.success).not.toHaveBeenCalled()
  })

  it('keeps the editor draft after a rejected configuration save', async () => {
    const { wrapper } = await mountSettings('/settings/notifications')
    api.updateNotificationChannel.mockRejectedValueOnce(new Error('invalid configuration'))
    await wrapper
      .get('[data-channel="telegram"] button[aria-label="settings.editChannel"]')
      .trigger('click')
    await wrapper.get('#settings-channel-botToken').setValue('draft-token')
    await wrapper.get('#settings-channel-save').trigger('click')
    await flushPromises()

    expect((wrapper.get('#settings-channel-botToken').element as HTMLInputElement).value).toBe(
      'draft-token',
    )
    await wrapper.get('#settings-channel-save').trigger('click')
    await flushPromises()
    expect(api.updateNotificationChannel).toHaveBeenLastCalledWith(
      'telegram',
      expect.objectContaining({ name: 'Telegram', botToken: 'draft-token', recipients: ['10001'] }),
    )
    expect(wrapper.find('#settings-channel-save').exists()).toBe(false)
    expect(api.updateAuth).not.toHaveBeenCalled()
    expect(api.updateNotifications).not.toHaveBeenCalled()
  })

  it('saves updated tag lists and key/value fields', async () => {
    const { wrapper } = await mountSettings('/settings/notifications')

    await wrapper
      .get('[data-channel="telegram"] button[aria-label="settings.editChannel"]')
      .trigger('click')
    await wrapper.get('#settings-channel-recipients .tags-input-add').trigger('click')

    const keyValueField = wrapper.findComponent(SettingsKeyValueField)
    const addButton = keyValueField
      .findAll('button')
      .find((button) => button.text().includes('settings.addHeader'))
    await addButton?.trigger('click')

    let inputs = keyValueField.findAll('input')
    await inputs[2]?.setValue('X-Sigmo')
    inputs = keyValueField.findAll('input')
    await inputs[3]?.setValue('enabled')
    await keyValueField.findAll('button')[1]?.trigger('click')
    await wrapper.get('#settings-channel-save').trigger('click')
    await flushPromises()

    const payload = api.updateNotificationChannel.mock
      .calls[0]?.[1] as SettingsValues['channels'][string]
    expect(payload.recipients).toEqual(['10001', '10002'])
    expect(payload.headers).toEqual({ 'X-Sigmo': 'enabled' })
  })

  it('holds routing selections and restores the switch after a rejected toggle', async () => {
    const settings = response()
    settings.values.notifications.channels = ['telegram']
    const { wrapper } = await mountSettings('/settings/notifications', settings)
    const toggle = () => wrapper.get('[data-channel="telegram"] [role="switch"]')
    api.setNotificationChannelEnabled.mockRejectedValueOnce(new Error('last OTP channel'))
    await toggle().trigger('click')
    await flushPromises()
    expect(toggle().attributes('aria-checked')).toBe('true')

    await toggle().trigger('click')
    await flushPromises()
    expect(api.setNotificationChannelEnabled).toHaveBeenLastCalledWith('telegram', false)
    expect(toggle().attributes('aria-checked')).toBe('false')
    expect(
      wrapper.get('#settings-notifications-channels-telegram').attributes('aria-checked'),
    ).toBe('true')
    expect(api.updateNotificationChannel).not.toHaveBeenCalled()
  })

  it('confirms deletion and removes the instance from routing without clearing drafts', async () => {
    const settings = response()
    settings.values.channels.email = { type: 'email', name: 'Email', enabled: true }
    settings.values.notifications.channels = ['telegram']
    const { wrapper } = await mountSettings('/settings/notifications', settings)
    await wrapper.get('#settings-notifications-channels-email').trigger('click')
    await wrapper
      .get('[data-channel="telegram"] button[aria-label="settings.deleteChannel"]')
      .trigger('click')
    expect(api.deleteNotificationChannel).not.toHaveBeenCalled()
    await wrapper.get('#settings-confirm-delete-channel').trigger('click')
    await flushPromises()

    expect(api.deleteNotificationChannel).toHaveBeenCalledWith('telegram')
    expect(wrapper.find('#settings-notifications-channels-telegram').exists()).toBe(false)
    await wrapper.get('#settings-notifications-save').trigger('click')
    await flushPromises()
    expect(api.updateNotifications).toHaveBeenCalledWith({ channels: ['email'] })
  })

  it('reconciles routing when another client deletes a channel', async () => {
    const settings = response()
    settings.values.channels.email = { type: 'email', name: 'Email', enabled: true }
    settings.values.channels.http = { type: 'http', name: 'Webhook', enabled: true }
    settings.values.auth.otpChannels = ['telegram']
    settings.values.notifications.channels = ['telegram']
    const { wrapper, router } = await mountSettings('/settings/notifications', settings)
    await wrapper.get('#settings-notifications-channels-http').trigger('click')

    const saved = clone(settings)
    delete saved.values.channels.telegram
    saved.values.auth.otpChannels = ['email']
    saved.values.notifications.channels = []
    saved.values.channels.http = { type: 'http', name: 'Webhook', enabled: false }
    api.setNotificationChannelEnabled.mockResolvedValueOnce({ data: ref(saved) })
    await wrapper.get('[data-channel="http"] [role="switch"]').trigger('click')
    await flushPromises()

    await navigate(router, '/settings/auth')
    expect(wrapper.get('#settings-auth-otpChannels-email').attributes('aria-checked')).toBe('true')
    await navigate(router, '/settings/notifications')
    await wrapper.get('#settings-notifications-save').trigger('click')
    await flushPromises()
    expect(api.updateNotifications).toHaveBeenCalledWith({ channels: ['http'] })
  })

  it('serializes settings saves while a notification request is pending', async () => {
    const { wrapper, router } = await mountSettings('/settings/notifications')
    let resolveNotification: ((value: SettingsApiResult) => void) | undefined
    api.setNotificationChannelEnabled.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveNotification = resolve
        }),
    )

    await wrapper.get('[data-channel="telegram"] [role="switch"]').trigger('click')
    await navigate(router, '/settings/auth')

    const authSave = wrapper
      .findAll<HTMLButtonElement>('main button')
      .find((button) => button.text().includes('settings.save'))
    expect(authSave).toBeDefined()
    expect(authSave?.element.disabled).toBe(true)
    await authSave?.trigger('click')
    expect(api.updateAuth).not.toHaveBeenCalled()

    resolveNotification?.({ data: ref<SettingsResponse>(response()) })
    await flushPromises()
    expect(authSave?.element.disabled).toBe(false)
  })
})
