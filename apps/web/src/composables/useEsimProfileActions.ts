import { computed, onScopeDispose, ref, watch, type Ref } from 'vue'
import { useForm } from '@tanstack/vue-form'
import { useI18n } from 'vue-i18n'
import { z } from 'zod'

import { useEsimApi } from '@/apis/esim'
import { useReminderApi } from '@/apis/reminder'
import { sessionRevision } from '@/lib/authSession'
import { validateOnInteraction } from '@/lib/formValidation'
import type { EsimProfile } from '@/types/esim'
import type { Reminder, ReminderPayload } from '@/types/reminder'

interface ProfileDialog {
  kind: 'enable' | 'delete' | 'rename' | 'reminder' | 'details'
  target: Pick<EsimProfile, 'id' | 'seId' | 'iccid'>
  pending?: 'enable' | 'delete' | 'saveReminder' | 'clearReminder'
}

/** Resolves each action against the latest inventory for this device visit. */
export function useEsimProfileActions(
  props: { readonly modemId: string; readonly refreshModem?: () => Promise<void> },
  profiles: Ref<EsimProfile[]>,
  onSuccess: (message: string) => void,
) {
  const { t } = useI18n()
  const esimApi = useEsimApi()
  const reminderApi = useReminderApi()
  const dialog = ref<ProfileDialog>()
  const pending = computed(() => dialog.value?.pending)
  const historySource = ref('')
  const selected = computed(() => {
    const target = dialog.value?.target
    if (!target) return
    return profiles.value.find(
      (item) => item.id === target.id && item.seId === target.seId && item.iccid === target.iccid,
    )
  })

  // An inventory refresh may replace the object while a write is in flight.
  function updateSelected(changes: Partial<EsimProfile>) {
    const current = selected.value
    if (!current) return
    profiles.value = profiles.value.map((item) =>
      item === current ? { ...item, ...changes } : item,
    )
  }

  const renameSchema = z.object({
    name: z
      .string()
      .trim()
      .min(1, t('modemDetail.validation.required'))
      .refine(
        (value) => new TextEncoder().encode(value).length <= 64,
        t('modemDetail.validation.maxBytes'),
      ),
  })

  const renameForm = useForm({
    validationLogic: validateOnInteraction,
    validators: { onDynamic: renameSchema },
    defaultValues: { name: '' },
    onSubmit: async ({ value }): Promise<void> => {
      const owner = dialog.value
      const profile = selected.value
      if (owner?.kind !== 'rename' || !profile) return
      const { name } = renameSchema.parse(value)
      try {
        await esimApi.updateEsimNickname(props.modemId, profile.seId, profile.iccid, name)
        if (dialog.value !== owner) return
        updateSelected({ name, profileNickname: name })
        dialog.value = undefined
      } catch (err) {
        console.error('[EsimProfileSection] Failed to update nickname:', err)
      }
    },
  })
  const renameSubmitting = renameForm.useSelector((state) => state.isSubmitting)

  function openDialog(kind: ProfileDialog['kind'], profile: EsimProfile) {
    if (dialog.value || renameSubmitting.value) return
    if ((kind === 'delete' || kind === 'enable') && profile.enabled) return
    if (kind === 'delete') historySource.value = ''
    if (kind === 'rename') renameForm.reset({ name: profile.name })
    const { id, seId, iccid } = profile
    dialog.value = { kind, target: { id, seId, iccid } }
  }

  function closeDialog() {
    if (pending.value || renameSubmitting.value) return
    dialog.value = undefined
  }

  function reset() {
    dialog.value = undefined
    historySource.value = ''
    renameForm.reset()
  }
  watch([() => props.modemId, sessionRevision], reset, { flush: 'sync' })
  onScopeDispose(() => {
    dialog.value = undefined
  })

  const action = computed(() => dialog.value?.kind)
  const needsConfirmation = computed(() => action.value === 'enable' || action.value === 'delete')
  const prompt = computed<string>((previous) => {
    if (!needsConfirmation.value) return previous ?? ''
    const name = selected.value?.name ?? ''
    return action.value === 'delete'
      ? t('modemDetail.confirm.delete', { name })
      : t('modemDetail.confirm.enable', { name })
  })

  watch(
    () =>
      dialog.value &&
      !pending.value &&
      !renameSubmitting.value &&
      (!selected.value || (needsConfirmation.value && selected.value.enabled)),
    (invalid) => {
      if (invalid) closeDialog()
    },
  )

  async function confirmAction() {
    const owner = dialog.value
    const profile = selected.value
    if (!owner || !profile || profile.enabled || pending.value) return
    if (owner.kind !== 'delete' && owner.kind !== 'enable') return
    owner.pending = owner.kind
    try {
      if (owner.kind === 'delete') {
        await esimApi.deleteEsim(props.modemId, profile.seId, profile.iccid)
        if (dialog.value !== owner) return
        const current = selected.value
        if (current) profiles.value = profiles.value.filter((item) => item !== current)
        historySource.value = profile.iccid
      } else {
        await esimApi.enableEsim(props.modemId, profile.seId, profile.iccid)
        if (dialog.value !== owner) return
        if (props.refreshModem) await props.refreshModem()
        else updateSelected({ enabled: true })
        if (dialog.value !== owner) return
        onSuccess(t('modemDetail.esim.enableSuccess', { name: profile.name }))
      }
      dialog.value = undefined
    } catch (err) {
      console.error('[EsimProfileSection] Profile action failed:', err)
    } finally {
      owner.pending = undefined
    }
  }

  async function updateReminder(payload?: ReminderPayload) {
    const owner = dialog.value
    const profile = selected.value
    if (owner?.kind !== 'reminder' || !profile || pending.value) return
    owner.pending = payload ? 'saveReminder' : 'clearReminder'
    try {
      const { seId, iccid } = profile
      let reminder: Reminder | undefined
      if (payload)
        reminder = await reminderApi.saveEsimReminder(props.modemId, seId, iccid, payload)
      else await reminderApi.deleteEsimReminder(props.modemId, seId, iccid)
      if (dialog.value !== owner || !selected.value) return
      updateSelected({ reminder })
      dialog.value = undefined
      onSuccess(t(payload ? 'modemDetail.reminder.saved' : 'modemDetail.reminder.cleared'))
    } catch (err) {
      console.error('[EsimProfileSection] Failed to update reminder:', err)
    } finally {
      owner.pending = undefined
    }
  }

  return {
    action,
    selected,
    pending,
    historySource,
    openDialog,
    closeDialog,
    needsConfirmation,
    prompt,
    confirmAction,
    updateReminder,
    renameForm,
    RenameField: renameForm.Field,
    renameSubmitting,
  }
}
