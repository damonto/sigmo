import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import EsimProfileDetailsDialog from '@/components/esim/EsimProfileDetailsDialog.vue'
import { invalidateSession } from '@/lib/authSession'
import { writeClipboardText } from '@/lib/clipboard'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { EsimProfile } from '@/types/esim'

const getDownloadRecord = vi.hoisted(() => vi.fn())
vi.mock('@/apis/esim', () => ({ useEsimApi: () => ({ getDownloadRecord }) }))
vi.mock('@/lib/clipboard', () => ({ writeClipboardText: vi.fn() }))
enableAutoUnmount(afterEach)
beforeEach(() => vi.resetAllMocks())

const record = {
  iccid: '8986000000000000001',
  name: 'Travel',
  smdp: 'smdp.example',
  matchingId: '000042',
  confirmationCode: '',
  downloadedAt: '2026-05-03T12:00:00Z',
}
const profile: EsimProfile = {
  id: record.iccid,
  iccid: record.iccid,
  name: record.name,
  seId: 'se1',
  seLabel: 'eUICC',
  enabled: false,
  profileName: 'Travel',
  profileStateName: 'Disabled',
  profileClass: 'Operational',
  serviceProviderName: 'Example',
  profileOwner: { mcc: '', mnc: '' },
  regionCode: '',
}

function delayedRecord() {
  let finish: (() => void) | undefined
  const promise = new Promise<typeof record>((resolve) => {
    finish = () => resolve(record)
  })
  if (!finish) throw new Error('record delivery was not initialized')
  return { promise, finish }
}

const passthrough = { template: '<div><slot /></div>' }
const ui = (locale: string) => ({
  plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
  stubs: {
    Dialog: passthrough,
    DialogContent: passthrough,
    DialogHeader: passthrough,
    DialogDescription: passthrough,
    DialogTitle: passthrough,
    EsimProfileAvatar: true,
  },
})

function mountDetails(locale = 'en', open = true) {
  return mount(EsimProfileDetailsDialog, { props: { open, profile }, global: ui(locale) })
}

describe('eSIM profile download information', () => {
  it('displays the record alongside Profile Owner on open and copies the original code', async () => {
    getDownloadRecord.mockResolvedValue(record)
    const view = mountDetails('zh', false)
    expect(getDownloadRecord).not.toHaveBeenCalled()
    await view.setProps({ open: true })
    await flushPromises()
    expect(getDownloadRecord).toHaveBeenCalledExactlyOnceWith(
      profile.iccid,
      expect.any(AbortSignal),
    )
    expect(view.findAll('section > h2').map((heading) => heading.text())).toEqual([
      zh.modemDetail.esim.profileDetailsTitle,
      zh.modemDetail.esim.profileOwner,
      zh.esimRecords.details,
    ])
    expect(view.find('button[aria-expanded]').exists()).toBe(false)
    expect(view.text()).toContain(record.smdp)
    expect(view.text()).toContain(zh.esimRecords.notProvided)
    await view.get('button[aria-label="复制 Matching ID"]').trigger('click')
    expect(writeClipboardText).toHaveBeenCalledExactlyOnceWith('000042')
  })

  it('ignores the old profile response after switching to a card without a record', async () => {
    const pending = delayedRecord()
    getDownloadRecord.mockReturnValueOnce(pending.promise).mockResolvedValue(null)
    const view = mountDetails()
    const next = { ...profile, iccid: '8986000000000000002', id: 'another' }
    await view.setProps({ profile: next })
    expect(getDownloadRecord).toHaveBeenLastCalledWith(next.iccid, expect.any(AbortSignal))
    pending.finish()
    await flushPromises()
    expect(view.get('[role="status"]').text()).toBe(en.esimRecords.missing)
    expect(view.text()).not.toContain(record.matchingId)
  })

  it('clears credentials on session change and ignores an abandoned response after closing', async () => {
    const pending = delayedRecord()
    getDownloadRecord.mockResolvedValueOnce(record).mockReturnValueOnce(pending.promise)
    const view = mountDetails()
    await flushPromises()
    expect(view.text()).toContain(record.matchingId)
    invalidateSession()
    await nextTick()
    expect(view.text()).not.toContain(record.matchingId)
    expect(view.get('[role="status"]').text()).toBe(en.modemDetail.actions.loading)
    await view.setProps({ open: false })
    expect(view.text()).not.toContain(en.esimRecords.details)
    getDownloadRecord.mockResolvedValueOnce(null)
    await view.setProps({ open: true })
    pending.finish()
    await flushPromises()
    expect(view.get('[role="status"]').text()).toBe(en.esimRecords.missing)
    expect(view.text()).not.toContain(record.matchingId)
  })

  it('retries a failed read in the open details', async () => {
    getDownloadRecord.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(record)
    const view = mountDetails()
    await flushPromises()
    await view.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(view.text()).toContain(record.matchingId)
  })
})
