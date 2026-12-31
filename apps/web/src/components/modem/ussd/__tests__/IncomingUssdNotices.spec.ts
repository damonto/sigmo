import { flushPromises, mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import IncomingUssdNotices from '../IncomingUssdNotices.vue'

const api = vi.hoisted(() => ({ incoming: vi.fn(), respond: vi.fn() }))
vi.mock('@/apis/ussd', () => ({ useUssdApi: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

it('shows the current SIM and replies to the exact network prompt', async () => {
  api.incoming.mockResolvedValue([
    { id: 'old', profileId: 'other', text: 'another line', replyAllowed: true },
    { id: 'notice', profileId: 'line', text: 'balance', replyAllowed: false },
    { id: 'prompt', profileId: 'line', text: 'choose', replyAllowed: true },
  ])
  const wrapper = mount(IncomingUssdNotices, { props: { modemId: 'device', profileId: 'line' } })
  try {
    await flushPromises()
    expect(wrapper.text()).toContain('balance')
    expect(wrapper.text()).not.toContain('another line')
    expect(wrapper.findAll('form')).toHaveLength(1)
    await wrapper.get('input').setValue('2')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.respond).toHaveBeenCalledWith('device', 'prompt', '2')
    expect(wrapper.find('form').exists()).toBe(false)
  } finally {
    wrapper.unmount()
  }
})

it('ignores a poll that still showed the prompt as open when the reply was sent', async () => {
  vi.useFakeTimers()
  const prompt = { id: 'one', profileId: 'line', text: 'choose', replyAllowed: true }
  let finishPoll!: (items: (typeof prompt)[]) => void
  api.incoming.mockResolvedValueOnce([prompt]).mockImplementationOnce(
    () =>
      new Promise<(typeof prompt)[]>((resolve) => {
        finishPoll = resolve
      }),
  )
  const wrapper = mount(IncomingUssdNotices, { props: { modemId: 'device', profileId: 'line' } })
  try {
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await wrapper.get('input').setValue('2')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    finishPoll([prompt])
    await flushPromises()
    expect(wrapper.text()).toContain('choose')
    expect(wrapper.find('form').exists()).toBe(false)
  } finally {
    wrapper.unmount()
    vi.useRealTimers()
  }
})
