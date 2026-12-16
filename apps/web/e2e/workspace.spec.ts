import { expect, test, type Page } from '@playwright/test'

const devices = ['A', 'B'].map((id) => {
  const sim = {
    slot: 1,
    active: true,
    operatorName: 'Example',
    operatorIdentifier: '310260',
    regionCode: 'US',
    identifier: 'sim-' + id,
  }
  return {
    id,
    name: 'Device ' + id,
    sim,
    slots: [sim],
    simKind: 'physical',
    manufacturer: 'Example',
    primaryPort: '',
    firmwareRevision: '',
    hardwareRevision: '',
    number: '',
    state: 'registered',
    registrationState: 'home',
    registeredOperator: { name: 'Example', code: '310260' },
    accessTechnology: 'LTE',
    signalQuality: 80,
    airplaneMode: false,
  }
})

async function mockWorkspace(page: Page) {
  const writes: string[] = []
  const settings = new Map(devices.map(({ id }) => [id, { alias: 'Alias ' + id, mss: 128 }]))
  await page.route('https://**/*', (route) => route.abort())
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/api/v1/**', async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname.slice('/api/v1/'.length)
    const [, id, section] = path.split('/')
    let json: unknown = { items: [], nextCursor: '' }
    if (request.method() !== 'GET') writes.push(request.method() + ' ' + path)
    if (path === 'auth/methods') json = { version: 1, mode: 'none', methods: [] }
    else if (path === 'license') json = { authorized: true, deviceId: 'a'.repeat(32) }
    else if (path === 'capabilities') json = { features: [] }
    else if (path === 'modems') json = devices
    else if (path === 'app') json = { version: 'v1.0.0' }
    else if (path.startsWith('modems/') && id) {
      if (!section) json = devices.find((d) => d.id === id)
      if (section === 'settings') {
        if (request.method() === 'PUT') settings.set(id, JSON.parse(request.postData() ?? '{}'))
        json = settings.get(id)
      }
      if (section === 'calls') json = []
    }
    await route.fulfill({ json })
  })
  return { writes, settings }
}

test('guards unsaved device changes and submits only the current draft', async ({ page }) => {
  const { writes, settings } = await mockWorkspace(page)
  await page.goto('/modems/A/settings/device')
  const alias = page.locator('#modem-alias')
  await expect(alias).toHaveValue('Alias A')
  await expect(page.locator('.fi-us').first()).toHaveCSS('background-image', /url\(/)
  await alias.fill('Unsaved')
  const other = page.locator('nav a[href="/modems/B/settings/device"]')
  await other.focus()
  await page.keyboard.press('Enter')
  const stay = page.getByRole('button', { name: 'Stay on this page' })
  await expect(stay).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(alias).toHaveValue('Unsaved')
  await other.click()
  await page.getByRole('button', { name: 'Discard changes', exact: true }).click()
  await expect(alias).toHaveValue('Alias B')
  await alias.fill('Only B')
  await page.getByRole('button', { name: 'Update', exact: true }).click()
  await expect.poll(() => settings.get('B')?.alias).toBe('Only B')
  expect(writes).toEqual(['PUT modems/B/settings'])
})

test('supports Chinese and a narrow viewport without blocking zoom', async ({ page }) => {
  await mockWorkspace(page)
  await page.addInitScript(() =>
    Object.defineProperty(navigator, 'languages', { value: ['zh-CN'] }),
  )
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/modems/A/settings/device')
  await expect(page.locator('html')).toHaveAttribute('lang', 'zh')
  await expect(page.locator('meta[name="viewport"]')).not.toHaveAttribute(
    'content',
    /maximum-scale|user-scalable/,
  )
  await expect(page.locator('#modem-alias')).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.evaluate(() => {
    document.documentElement.style.zoom = '200%'
  })
  await expect(page.locator('#modem-alias')).toBeVisible()
  await page.locator('#modem-alias').fill('缩放测试')
  await expect(page.locator('#modem-alias')).toHaveValue('缩放测试')
})

test('an unavailable lazy page offers recovery without reloading the active draft', async ({
  page,
}) => {
  await mockWorkspace(page)
  await page.goto('/modems/A/settings/device')
  const alias = page.locator('#modem-alias')
  await expect(alias).toHaveValue('Alias A')
  await alias.fill('Keep me')
  await page.route('**/assets/ModemMessagesView-*.js', (route) => route.abort())
  await page.getByRole('link', { name: 'Messages', exact: true }).click()
  await page.getByRole('button', { name: 'Later', exact: true }).click()
  await expect(alias).toHaveValue('Keep me')
})

test('refreshes expanded history without moving a reader until they jump', async ({ page }) => {
  await mockWorkspace(page)
  const message = (id: number) => ({
    id,
    conversationId: 'one',
    profileId: 'sim-A',
    modemId: 'A',
    sender: '12345',
    recipient: '56789',
    text: 'Row ' + id,
    timestamp: new Date(1700000000000 + id * 1000).toISOString(),
    incoming: true,
    read: true,
    status: 'received',
  })
  const thread = {
    id: 'one',
    participant: '12345',
    latestMessage: message(40),
    unreadCount: 0,
    markedUnread: false,
  }
  let latest = 40
  await page.route('**/api/v1/message-threads**', async (route) => {
    const url = new URL(route.request().url())
    const older = url.searchParams.get('cursor') === 'older'
    const items = Array.from({ length: 20 }, (_, i) => message((older ? 1 : latest - 19) + i))
    const json = url.pathname.endsWith('/messages')
      ? { items, nextCursor: older ? '' : 'older' }
      : url.pathname.endsWith('/one')
        ? thread
        : { items: [thread], nextCursor: '', unreadCount: 0, revision: 1, backendId: 'local' }
    await route.fulfill({ json })
  })
  await page.goto('/messages/one')
  const older = page.getByRole('button', { name: 'Older messages' })
  await older.click()
  const first = page.getByText('Row 1', { exact: true })
  await first.scrollIntoViewIfNeeded()
  await expect(first).toBeInViewport()
  latest++
  await page.evaluate(() => window.dispatchEvent(new Event('sigmo:communication-changed')))
  const jump = page.getByRole('button', { name: /Jump to latest/ })
  await expect(jump).toBeVisible()
  await expect(first).toBeInViewport()
  await jump.click()
  await expect(page.getByText('Row 41', { exact: true })).toBeInViewport()
  latest++
  await page.evaluate(() => window.dispatchEvent(new Event('sigmo:communication-changed')))
  await expect(page.getByText('Row 42', { exact: true })).toBeInViewport()
  await expect(jump).toHaveCount(0)
})

test('blocks history navigation until an eSIM attempt is explicitly cancelled', async ({
  page,
}) => {
  await mockWorkspace(page)
  await page.route('**/api/v1/modems/A', (route) =>
    route.fulfill({ json: { ...devices[0], simKind: 'euicc' } }),
  )
  await page.route('**/api/v1/modems/A/secure-elements', (route) =>
    route.fulfill({ json: { ses: [{ id: 'default', label: 'eUICC', eid: '1234' }] } }),
  )
  await page.route('**/api/v1/modems/A/esim-profiles', (route) =>
    route.fulfill({ json: { ses: [] } }),
  )
  await page.goto('/modems/B')
  await page.locator('nav a[href="/modems/A"]').click()
  await page.getByRole('button', { name: 'Install eSIM', exact: true }).click()
  await page.locator('input[name="smdp"]').fill('example.test')
  await page.getByRole('button', { name: 'Download', exact: true }).click()
  const progress = page.getByRole('heading', { name: 'Downloading eSIM' })
  await expect(progress).toBeVisible()
  await page.goBack()
  await expect(page).toHaveURL(/modems\/A$/)
  await expect(progress).toBeVisible()
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(progress).toHaveCount(0)
  await page.locator('nav a[href="/modems/B"]').click()
  await expect(page).toHaveURL(/modems\/B$/)
})

test('keeps notification actions on the selected device', async ({ page }) => {
  const { writes } = await mockWorkspace(page)
  await page.route('**/api/v1/modems/*/notifications', (route) => {
    const id = new URL(route.request().url()).pathname.split('/')[4]
    return route.fulfill({
      json: {
        ses: [
          {
            id: 'se' + id,
            label: 'SIM',
            notifications: [
              {
                sequenceNumber: '17',
                operation: 'enable',
                iccid: 'Card ' + id,
                smdp: 'example.test',
              },
            ],
          },
        ],
      },
    })
  })
  await page.goto('/modems/A/notifications')
  await expect(page.getByText('Card A')).toBeVisible()
  await page.getByRole('button', { name: 'Delete', exact: true }).click()
  await page.keyboard.press('Escape')
  await page.locator('nav a[href="/modems/B/notifications"]').click()
  await expect(page.getByText('Card A')).toHaveCount(0)
  await expect(page.getByText('Card B')).toBeVisible()
  await page.getByRole('button', { name: 'Resend' }).click()
  await expect.poll(() => writes.length).toBe(1)
  await page.getByRole('button', { name: 'Delete', exact: true }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Delete', exact: true }).click()
  await expect
    .poll(() => writes)
    .toEqual([
      'POST modems/B/secure-elements/seB/notifications/17/deliveries',
      'DELETE modems/B/secure-elements/seB/notifications/17',
    ])
})

test('keeps background ringing attached to the same modem across routes', async ({ page }) => {
  await mockWorkspace(page)
  const listeners: Array<(state: string) => void> = []
  await page.routeWebSocket('**/modems/B/calls/events', (socket) => {
    const time = new Date().toISOString()
    listeners.push((state) =>
      socket.send(
        JSON.stringify({
          type: 'call',
          call: {
            callID: 'call-b',
            modemId: 'B',
            direction: 'incoming',
            route: 'modem',
            number: '12345',
            hold: 'none',
            reason: '',
            startedAt: time,
            answeredAt: '',
            endedAt: state === 'ended' ? time : '',
            updatedAt: new Date().toISOString(),
            state,
          },
        }),
      ),
    )
  })
  await page.goto('/modems/A/settings/device')
  await expect.poll(() => listeners.length).toBe(1)
  for (const publish of listeners) publish('ringing')
  const answer = page.getByRole('button', { name: 'Answer', exact: true })
  await expect(answer).toBeVisible()
  await page.getByRole('link', { name: 'Contacts', exact: true }).click()
  await expect(page).toHaveURL(/\/contacts$/)
  await expect(answer).toBeVisible()
  await expect.poll(() => listeners.length).toBe(2)
  for (const publish of listeners) publish('ended')
  await expect(answer).toHaveCount(0)
})

test.describe('production worker', () => {
  test.use({ serviceWorkers: 'allow' })
  test('an open tab can load a lazy route after controller replacement', async ({ page }) => {
    await mockWorkspace(page)
    await page.goto('/modems/A/settings/device')
    const alias = page.locator('#modem-alias')
    await expect(alias).toHaveValue('Alias A')
    await page.evaluate(async () => {
      await navigator.serviceWorker.ready
      if (!navigator.serviceWorker.controller) {
        await new Promise<void>((resolve) =>
          navigator.serviceWorker.addEventListener('controllerchange', () => resolve(), {
            once: true,
          }),
        )
      }
    })
    await alias.fill('Keep this draft')
    await page.evaluate(async () => {
      await navigator.serviceWorker.register('/sw.js?replacement', { scope: '/' })
    })
    await expect
      .poll(() => page.evaluate(() => navigator.serviceWorker.controller?.scriptURL), {
        timeout: 12000,
      })
      .toContain('?replacement')
    await expect(alias).toHaveValue('Keep this draft')
    await alias.fill('Alias A')
    await page.getByRole('link', { name: 'Contacts', exact: true }).click()
    await expect(page).toHaveURL(/\/contacts$/)
  })
})

test('keeps one WebRTC offer across navigation and releases synthetic audio on hangup', async ({
  page,
}) => {
  await mockWorkspace(page)
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'mediaDevices', {
      value: {
        enumerateDevices: async () => [],
        getUserMedia: async () => {
          const stream = new AudioContext().createMediaStreamDestination().stream
          Object.defineProperty(document, 'testAudioState', {
            get: () => stream.getAudioTracks()[0]?.readyState,
            configurable: true,
          })
          return stream
        },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
    })
  })
  const audioState = () => page.evaluate(() => Reflect.get(document, 'testAudioState'))
  const time = new Date().toISOString()
  const call = {
    callID: 'media',
    modemId: 'A',
    route: 'volte',
    direction: 'outgoing',
    number: '12345',
    state: 'active',
    hold: 'none',
    reason: '',
    startedAt: time,
    answeredAt: time,
    endedAt: '',
    updatedAt: time,
  }
  await page.route('**/modems/A/calls', (route) => route.fulfill({ json: [call] }))
  await page.route('**/modems/A/calls/media', (route) =>
    route.fulfill({
      json: {
        ...call,
        state: 'ended',
        endedAt: new Date().toISOString(),
        updatedAt: new Date().toISOString(),
      },
    }),
  )
  await page.route('**/call-media/ice-servers', (route) =>
    route.fulfill({ json: { iceServers: [] } }),
  )
  let offers = 0
  await page.routeWebSocket('**/modems/A/calls/media/webrtc/sessions', (socket) => {
    socket.onMessage((data) => {
      if (typeof data === 'string' && JSON.parse(data).type === 'offer') offers++
    })
  })
  await page.goto('/modems/A/settings/device')
  await expect.poll(() => offers).toBe(1)
  await expect.poll(audioState).toBe('live')
  await page.locator('nav a[href="/modems/B/settings/device"]').click()
  await expect(page.locator('#modem-alias')).toHaveValue('Alias B')
  await expect.poll(audioState).toBe('live')
  await page.getByRole('button', { name: 'Hang up', exact: true }).click()
  await expect.poll(audioState).toBe('ended')
  expect(offers).toBe(1)
})
