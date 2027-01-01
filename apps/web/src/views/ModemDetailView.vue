<script setup lang="ts">
import { computed, defineAsyncComponent, ref, shallowRef, watch } from 'vue'
import {
  Bell,
  CalendarClock,
  ChevronRight,
  CreditCard,
  Download,
  Info,
  KeyRound,
  Plus,
} from '@lucide/vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { toast } from 'vue-sonner'

import ReminderDialog from '@/components/ReminderDialog.vue'
import EsimDiscoverDialog from '@/components/esim/EsimDiscoverDialog.vue'
import EsimDownloadConfirmationModal from '@/components/esim/EsimDownloadConfirmationModal.vue'
import EsimDownloadPreviewModal from '@/components/esim/EsimDownloadPreviewModal.vue'
import EsimDownloadProgressModal from '@/components/esim/EsimDownloadProgressModal.vue'
import EsimDownloadResultModal from '@/components/esim/EsimDownloadResultModal.vue'
import EsimProfileSection from '@/components/esim/EsimProfileSection.vue'
import EsimSummaryCard from '@/components/esim/EsimSummaryCard.vue'
import EsimTransferDialog from '@/components/esim/EsimTransferDialog.vue'
import DraggableFab from '@/components/fab/DraggableFab.vue'
import AutomationScheduleBadge from '@/components/modem/AutomationScheduleBadge.vue'
import ModemDetailCard from '@/components/modem/ModemDetailCard.vue'
import ModemDetailHeader from '@/components/modem/ModemDetailHeader.vue'
import ModemNetworkSummary from '@/components/modem/ModemNetworkSummary.vue'
import ModemLineMsisdnDialog from '@/components/modem/settings/ModemLineMsisdnDialog.vue'
import SimAutomationsDialog from '@/components/modem/SimAutomationsDialog.vue'
import SimApplicationDialog from '@/components/modem/SimApplicationDialog.vue'
import SimPinDialog from '@/components/modem/SimPinDialog.vue'
import SimPinUnlockDialog from '@/components/modem/SimPinUnlockDialog.vue'
import SimSlotSwitcher from '@/components/modem/SimSlotSwitcher.vue'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { ScrollArea } from '@/components/ui/scroll-area'
import { useModemApi } from '@/apis/modem'
import { FEATURE, useCapabilities } from '@/composables/useCapabilities'
import { useEsimDiscover } from '@/composables/useEsimDiscover'
import { useEsimDownloadDialogs } from '@/composables/useEsimDownloadDialogs'
import { useEsimInstallSelection } from '@/composables/useEsimInstallSelection'
import { useEsimProfileQuickActions } from '@/composables/useEsimProfileQuickActions'
import type { TransferDevices } from '@/composables/useEsimTransferSession'
import { useModemDetail } from '@/composables/useModemDetail'
import { refreshModemList } from '@/composables/useModems'
import { usePhysicalReminder } from '@/composables/usePhysicalReminder'
import { automationLineKey, useScheduledAutomations } from '@/composables/useScheduledAutomations'
import { useSimApplicationSession } from '@/composables/useSimApplicationSession'
import { useSimPin } from '@/composables/useSimPin'
import { useSimSlotSwitch } from '@/composables/useSimSlotSwitch'
import { sessionRevision } from '@/lib/authSession'
import { formatReminderTimestamp } from '@/lib/datetime'
import type { AutomationLine } from '@/types/automation'
import type { EsimInstallPayload, EsimProfile, EsimTarget } from '@/types/esim'

const EsimInstallDialog = defineAsyncComponent(
  () => import('@/components/esim/EsimInstallDialog.vue'),
)

const route = useRoute()
const { t } = useI18n()
const { hasFeature, fetchCapabilities } = useCapabilities()
const modemApi = useModemApi()

const modemId = computed(() => (typeof route.params.id === 'string' ? route.params.id : 'unknown'))
const canTransferEsim = computed(() => hasFeature(FEATURE.esimTransfer))
const canUseWiFiCalling = computed(() => hasFeature(FEATURE.wifiCalling))
const {
  modem,
  seInfo,
  esimProfiles,
  isLoading,
  isSELoading,
  isEsimProfilesLoading,
  isSIMKindUnknown,
  isPhysicalModem,
  isEsimModem,
  setPhysicalReminder,
  fetchModemDetail,
  invalidateEsimProfiles,
  reconcileTransfer,
} = useModemDetail()

const simPinIdentity = computed(
  () =>
    `${modem.value?.sim.slot ?? ''}:${modem.value?.sim.identifier ?? ''}:${esimProfiles.value
      .filter((profile) => profile.enabled)
      .map((profile) => profile.id)
      .join(',')}`,
)
const simPin = useSimPin(modemId, simPinIdentity)
const needsSIMUnlock = computed(
  () =>
    modem.value?.state === 'locked' && (simPin.legacy.value ? modem.value.unlockSupported : true),
)
const openSIMUnlock = () => (simPin.legacy.value ? openPinUnlockDialog() : simPin.show())

const {
  available: simApplicationAvailable,
  profileIccid: simApplicationProfileIccid,
  currentView: simApplicationView,
  dialogOpen: simApplicationDialogOpen,
  errorMessage: simApplicationErrorMessage,
  openRootMenu: openSimApplication,
  selectMenuItem: selectSimApplicationMenuItem,
  submitInput: submitSimApplicationInput,
  submitInkey: submitSimApplicationInkey,
  respondConfirm: respondSimApplicationConfirm,
  back: backSimApplication,
} = useSimApplicationSession(modemId)

const currentEsimModem = computed(() => {
  const device = modem.value
  if (device?.id === modemId.value && isEsimModem.value && !device.switching) return device
})

const {
  open: installDialogOpen,
  elements: installElements,
  captureTarget: captureEsimTarget,
} = useEsimInstallSelection(currentEsimModem, seInfo, () => toast.error(t('errors.conflict')))
const transferDialogOpen = ref(false)
watch(
  [modemId, sessionRevision],
  () => {
    installDialogOpen.value = false
    transferDialogOpen.value = false
  },
  { flush: 'sync' },
)

const transferTarget = shallowRef<EsimTarget>()
const transferSEID = computed(() => {
  const target = transferTarget.value
  return target?.isCurrent() ? target.seId : ''
})
const remoteTransfer = ref(false)
const detailDialogOpen = ref(false)
const pinUnlockDialogOpen = ref(false)
const pinUnlockInput = ref('')
const pinUnlockError = ref('')
const pinUnlockDismissedFor = ref('')
const isPinUnlocking = ref(false)
const activeProfileActionsProfileId = ref<string | null>(null)
const automationLine = ref<AutomationLine>()
const scheduleModemId = computed(() => {
  if (modem.value?.id !== modemId.value) return
  if (isEsimModem.value || isPhysicalModem.value) return modemId.value
})
const { schedules: automationSchedules, refresh: refreshAutomationSchedules } =
  useScheduledAutomations(scheduleModemId)
const physicalAutomation = computed(() =>
  automationSchedules.value.get(automationLineKey(modem.value?.sim.identifier ?? '')),
)
const openESIMAutomations = (profile: EsimProfile) => {
  automationLine.value = {
    profileId: profile.iccid,
    modemId: modemId.value,
    seId: profile.seId,
    label: profile.name,
  }
}
const openPhysicalAutomations = () => {
  if (!modem.value?.sim.identifier) return
  automationLine.value = {
    profileId: modem.value.sim.identifier,
    modemId: modemId.value,
    label: physicalProfileName.value,
  }
}
watch(modemId, () => {
  automationLine.value = undefined
})
watch(
  () => modem.value?.sim.identifier,
  (profileId) => {
    const selected = automationLine.value
    if (selected && !selected.seId && selected.profileId !== profileId) {
      automationLine.value = undefined
    }
  },
)

const {
  confirmationCode,
  isProgressModalOpen,
  isPreviewModalOpen,
  isConfirmationModalOpen,
  isResultModalOpen,
  stageLabel,
  progressTitle,
  downloadResult,
  confirmationTitle,
  confirmationHint,
  confirmationPlaceholder,
  submitConfirmationCode,
  confirmPreview,
  closeDialog: closeDownloadDialog,
  progress,
  previewProfile,
  startDownload,
  cancelDownload,
} = useEsimDownloadDialogs(modemId, invalidateEsimProfiles)

const isInstallDisabled = computed(
  () => !currentEsimModem.value || isSELoading.value || !seInfo.value?.ses.length,
)

const installProfile = (payload: EsimInstallPayload) => {
  const target = captureEsimTarget(payload.seId)
  if (target) startDownload(payload, target.isCurrent)
}

const refreshModem = async (targetId = modemId.value) => {
  if (!targetId || targetId === 'unknown') return
  await fetchModemDetail(targetId, true)
}

const refreshAfterSimSwitch = () => {
  // List refresh errors are reported by the API client independently of the SIM switch.
  void refreshModemList().catch(() => undefined)
  return refreshModem()
}

const refreshAfterTransfer = (devices: TransferDevices) => {
  void refreshModemList().catch(() => undefined)
  void reconcileTransfer(devices)
}

const openInstallDialog = () => {
  if (isInstallDisabled.value) return
  installDialogOpen.value = true
}

const needsPinUnlock = computed(() => {
  return modem.value?.state === 'locked' && modem.value.unlockSupported
})

const handlePinUnlockCancel = () => {
  pinUnlockDismissedFor.value = modemId.value
  pinUnlockError.value = ''
}

const openPinUnlockDialog = () => {
  pinUnlockDismissedFor.value = ''
  pinUnlockError.value = ''
  pinUnlockDialogOpen.value = true
}

const handlePinUnlockSubmit = async () => {
  if (!modemId.value || modemId.value === 'unknown' || isPinUnlocking.value) return

  const targetId = modemId.value
  const targetSIM = simPinIdentity.value
  isPinUnlocking.value = true
  pinUnlockError.value = ''
  try {
    await modemApi.unlockSim(targetId, pinUnlockInput.value)
    if (targetId !== modemId.value || targetSIM !== simPinIdentity.value) return
    pinUnlockDismissedFor.value = ''
    pinUnlockDialogOpen.value = false
    pinUnlockInput.value = ''
    toast.success(t('modemDetail.unlock.success'))
    await refreshModem()
  } catch (err) {
    if (targetId !== modemId.value || targetSIM !== simPinIdentity.value) return
    pinUnlockError.value = err instanceof Error ? err.message : t('modemDetail.unlock.error')
  } finally {
    if (targetId === modemId.value && targetSIM === simPinIdentity.value) {
      pinUnlockInput.value = ''
      isPinUnlocking.value = false
    }
  }
}

const showSuccess = (message: string) => {
  toast.success(message)
}

const physicalProfileName = computed(() => {
  if (!modem.value) return ''
  return modem.value.sim.operatorName || modem.value.sim.identifier
})

const {
  physicalReminderOpen,
  physicalReminderSaving,
  physicalReminderDeleting,
  updatePhysicalReminder,
} = usePhysicalReminder(modemId, modem, simPinIdentity, setPhysicalReminder, showSuccess)

const shouldLoadProfileQuickActions = computed(() => activeProfileActionsProfileId.value !== null)
const shouldLoadWiFiCallingQuickActions = computed(
  () => canUseWiFiCalling.value && activeProfileActionsProfileId.value !== null,
)

const {
  msisdnDialogOpen,
  msisdnInput,
  isMsisdnUpdating,
  isMsisdnValid,
  isInternetConnected,
  isInternetBusy,
  settingsWiFiCallingEnabled,
  settingsWiFiCallingConnected,
  isWiFiCallingBusy,
  openMsisdnDialog,
  saveMsisdn,
  handleNetworkQuickToggle,
  handleWiFiCallingQuickToggle,
} = useEsimProfileQuickActions({
  modemId,
  modem,
  canUseWiFiCalling,
  loadInternetConnection: shouldLoadProfileQuickActions,
  loadWiFiCallingSettings: shouldLoadWiFiCallingQuickActions,
  refreshModem,
  onSuccess: showSuccess,
})

const { currentSimSlot, simSlots, handleSimSwitch } = useSimSlotSwitch({
  modemId,
  modem,
  refreshModem: refreshAfterSimSwitch,
  onSuccess: showSuccess,
})

const {
  discoverDialogOpen,
  discoverOptions,
  selectedDiscoverIndex,
  isDiscoverLoading,
  hasDiscoverSelection,
  openDiscoverDialog,
  confirmDiscoverSelection,
} = useEsimDiscover({
  modemId,
  installDialogOpen,
  captureTarget: captureEsimTarget,
  startDownload,
})

watch(
  [needsPinUnlock, modemId, simPin.legacy],
  ([needsUnlock, id]) => {
    if (!needsUnlock) {
      pinUnlockDialogOpen.value = false
      pinUnlockDismissedFor.value = ''
      pinUnlockError.value = ''
      return
    }
    if (simPin.legacy.value && pinUnlockDismissedFor.value !== id) {
      pinUnlockDialogOpen.value = true
    }
  },
  { immediate: true },
)

watch([modemId, simPinIdentity], () => {
  activeProfileActionsProfileId.value = null
  pinUnlockInput.value = ''
  pinUnlockError.value = ''
  pinUnlockDialogOpen.value = false
  isPinUnlocking.value = false
})

watch(simApplicationErrorMessage, (message) => {
  if (!message) return
  toast.error(t('modemDetail.simApplication.errorTitle'), {
    description: message,
  })
})

// Fetch modem detail when route changes or on mount
watch(
  modemId,
  async (id) => {
    if (!id || id === 'unknown') return
    await fetchModemDetail(id)
  },
  { immediate: true },
)

const openTransferDialog = (seId: string) => {
  if (!canTransferEsim.value) return
  const target = captureEsimTarget(seId)
  if (!target) return
  transferTarget.value = target
  installDialogOpen.value = false
  transferDialogOpen.value = true
}

const handleProfileActionsOpenChange = (profile: EsimProfile, open: boolean) => {
  if (!profile.enabled) return
  if (open) {
    activeProfileActionsProfileId.value = profile.id
    return
  }
  if (activeProfileActionsProfileId.value === profile.id) {
    activeProfileActionsProfileId.value = null
  }
}

void fetchCapabilities()
</script>

<template>
  <ModemDetailHeader
    :modem="modem"
    :is-loading="isLoading"
  >
    <template #actions>
      <Button
        v-if="isEsimModem"
        variant="ghost"
        size="icon"
        type="button"
        class="@modem-detail/modem:hidden"
        aria-haspopup="dialog"
        :aria-label="t('modemDetail.tabs.detail')"
        :title="t('modemDetail.tabs.detail')"
        @click="detailDialogOpen = true"
      >
        <Info
          class="size-4 text-muted-foreground"
          aria-hidden="true"
        />
      </Button>
    </template>
  </ModemDetailHeader>

  <SimPinDialog
    :controller="simPin"
    @updated="refreshModem"
  />

  <SimPinUnlockDialog
    v-if="modem"
    v-model:open="pinUnlockDialogOpen"
    v-model:pin="pinUnlockInput"
    :is-submitting="isPinUnlocking"
    :error="pinUnlockError"
    :lock-type="modem.unlockRequired"
    @submit="handlePinUnlockSubmit"
    @cancel="handlePinUnlockCancel"
  />

  <div
    v-if="!modem && !isLoading"
    class="rounded-2xl border border-dashed border-border p-8 text-sm text-muted-foreground"
  >
    {{ t('modemDetail.unknown') }}
  </div>

  <Alert
    v-if="modem?.switching"
    role="status"
  >
    <AlertTitle>{{ t('labels.simSwitching') }}</AlertTitle>
  </Alert>
  <Alert v-else-if="needsSIMUnlock && !pinUnlockDialogOpen && !simPin.open.value">
    <AlertTitle>{{ t('modemDetail.unlock.lockedTitle') }}</AlertTitle>
    <AlertDescription class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
      <span>{{
        simPin.legacy.value ? t('modemDetail.unlock.lockedDescription') : t('simPin.description')
      }}</span>
      <Button
        type="button"
        size="sm"
        class="w-full sm:w-auto"
        @click="openSIMUnlock"
      >
        {{ t('modemDetail.unlock.submit') }}
      </Button>
    </AlertDescription>
  </Alert>

  <div
    v-if="modem"
    class="grid gap-4 lg:grid-cols-[minmax(0,1fr)_clamp(14rem,27%,23rem)] lg:items-start"
  >
    <ModemNetworkSummary
      :modem="modem"
      class="lg:col-span-2"
    >
      <SimSlotSwitcher
        v-if="!needsPinUnlock && !modem.switching"
        v-model="currentSimSlot"
        :slots="simSlots"
        :signal-quality="modem.signalQuality"
        :registration-state="modem.registrationState"
        :access-technology="modem.accessTechnology"
        :registered-operator-name="modem.registeredOperator.name"
        :wifi-calling-connected="modem.wifiCallingConnected"
        :airplane-mode="modem.airplaneMode"
        :on-switch="handleSimSwitch"
      />
    </ModemNetworkSummary>

    <ModemDetailCard
      v-if="modem.switching"
      :modem="modem"
      :se-info="null"
    />
    <template v-else-if="isEsimModem">
      <div class="min-w-0 lg:rounded-xl lg:border lg:bg-card lg:p-4">
        <EsimProfileSection
          :key="modemId"
          :automation-schedules="automationSchedules"
          @open-automations="openESIMAutomations"
          :sim-pin-available="simPin.available.value"
          :sim-pin-profile-iccid="modem.sim.identifier"
          @open-sim-pin="simPin.show"
          v-model:profiles="esimProfiles"
          :loading="isEsimProfilesLoading"
          :modem-id="modemId"
          :refresh-modem="refreshAfterSimSwitch"
          :internet-connected="isInternetConnected"
          :internet-busy="isInternetBusy"
          :wifi-calling-available="canUseWiFiCalling"
          :wifi-calling-enabled="settingsWiFiCallingEnabled"
          :wifi-calling-connected="settingsWiFiCallingConnected"
          :wifi-calling-busy="isWiFiCallingBusy"
          :sim-application-available="simApplicationAvailable"
          :sim-application-profile-iccid="simApplicationProfileIccid"
          @success="showSuccess"
          @toggle-network="handleNetworkQuickToggle"
          @toggle-wifi-calling="handleWiFiCallingQuickToggle"
          @edit-phone-number="openMsisdnDialog"
          @profile-actions-open-change="handleProfileActionsOpenChange"
          @open-sim-application="openSimApplication"
        >
          <template #actions>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              class="hidden text-primary hover:text-primary lg:inline-flex"
              :disabled="isInstallDisabled"
              @click="openInstallDialog"
            >
              <Plus
                class="size-4"
                aria-hidden="true"
              />
              {{ t('modemDetail.esim.installButton') }}
            </Button>
          </template>
          <template #summary>
            <EsimSummaryCard
              :modem="modem"
              :se-info="seInfo"
              class="@modem-detail/modem:hidden lg:hidden"
            />
          </template>
        </EsimProfileSection>
      </div>

      <div class="hidden min-w-0 rounded-xl border bg-card p-4 @modem-detail/modem:block lg:block">
        <ModemDetailCard
          :modem="modem"
          :se-info="seInfo"
          variant="overview"
        />
      </div>
    </template>

    <!-- Physical modem: show detail card -->
    <div
      v-else-if="isPhysicalModem"
      class="min-w-0 space-y-3 lg:col-span-2"
    >
      <div class="flex flex-wrap items-center gap-2">
        <Button
          v-if="simPin.available.value"
          type="button"
          variant="outline"
          class="justify-start gap-2"
          aria-haspopup="dialog"
          @click="simPin.show"
        >
          <KeyRound
            class="size-4"
            aria-hidden="true"
          />
          {{ t('simPin.title') }}
        </Button>
        <Button
          v-if="modem.sim.identifier"
          type="button"
          variant="outline"
          class="justify-start gap-2"
          @click="physicalReminderOpen = true"
        >
          <Bell class="size-4" />
          {{ t('modemDetail.reminder.title') }}
        </Button>
        <Button
          v-if="modem.sim.identifier"
          type="button"
          variant="outline"
          class="justify-start gap-2"
          @click="openPhysicalAutomations"
        >
          <CalendarClock
            class="size-4"
            aria-hidden="true"
          />
          {{ t('automation.title') }}
        </Button>
        <Button
          v-if="simApplicationAvailable"
          type="button"
          variant="outline"
          class="justify-start gap-2"
          @click="openSimApplication"
        >
          <CreditCard class="size-4" />
          {{ t('modemDetail.simApplication.title') }}
        </Button>
      </div>
      <button
        v-if="modem.sim.reminder"
        type="button"
        aria-haspopup="dialog"
        class="flex w-full items-start gap-3 rounded-lg border bg-card px-4 py-3 text-left text-sm text-card-foreground transition-colors hover:bg-accent/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        @click="physicalReminderOpen = true"
      >
        <Bell
          class="mt-0.5 size-4 shrink-0 text-primary"
          aria-hidden="true"
        />
        <span class="min-w-0 flex-1">
          <span class="block font-medium">{{ t('modemDetail.reminder.title') }}</span>
          <span class="mt-0.5 block space-y-1 leading-relaxed text-muted-foreground">
            <span class="block">
              {{ t('modemDetail.reminder.nextAt') }}:
              <time :datetime="modem.sim.reminder.nextAt">{{
                formatReminderTimestamp(modem.sim.reminder.nextAt)
              }}</time>
            </span>
            <span class="block">
              {{
                modem.sim.reminder.repeatDays
                  ? t('modemDetail.reminder.everyDays', { days: modem.sim.reminder.repeatDays })
                  : t('modemDetail.reminder.once')
              }}
            </span>
            <span class="block whitespace-pre-wrap wrap-break-word">{{
              modem.sim.reminder.content
            }}</span>
          </span>
        </span>
        <ChevronRight
          class="size-4 shrink-0 self-center text-muted-foreground"
          aria-hidden="true"
        />
      </button>
      <div
        v-if="physicalAutomation"
        class="rounded-lg border bg-card px-4 py-3"
      >
        <AutomationScheduleBadge
          :automation="physicalAutomation"
          @edit="openPhysicalAutomations"
        />
      </div>
      <ModemDetailCard
        :modem="modem"
        :se-info="null"
        class="lg:rounded-xl lg:border lg:bg-card lg:p-4"
      />
    </div>

    <div
      v-else-if="isSIMKindUnknown"
      class="min-w-0 lg:col-span-2"
    >
      <ModemDetailCard
        :modem="modem"
        :se-info="null"
        class="lg:rounded-xl lg:border lg:bg-card lg:p-4"
      />
    </div>
  </div>

  <Dialog v-model:open="detailDialogOpen">
    <DialogContent
      v-if="modem && isEsimModem"
      class="sm:max-w-lg"
    >
      <DialogHeader>
        <DialogTitle>{{ t('modemDetail.tabs.detail') }}</DialogTitle>
        <DialogDescription class="sr-only">
          {{ t('modemDetail.tabs.detail') }}
        </DialogDescription>
      </DialogHeader>
      <ScrollArea class="pr-2 **:data-[slot=scroll-area-viewport]:max-h-[70vh]">
        <ModemDetailCard
          :modem="modem"
          :se-info="seInfo"
        />
      </ScrollArea>
    </DialogContent>
  </Dialog>

  <ModemLineMsisdnDialog
    v-model:open="msisdnDialogOpen"
    v-model:msisdn="msisdnInput"
    :is-updating="isMsisdnUpdating"
    :is-valid="isMsisdnValid"
    @save="saveMsisdn"
  />

  <SimApplicationDialog
    v-model:open="simApplicationDialogOpen"
    :view="simApplicationView"
    @select-menu-item="selectSimApplicationMenuItem"
    @submit-input="submitSimApplicationInput"
    @submit-inkey="submitSimApplicationInkey"
    @respond-confirm="respondSimApplicationConfirm"
    @back="backSimApplication"
  />

  <SimAutomationsDialog
    v-model="automationLine"
    @changed="refreshAutomationSchedules"
  />

  <ReminderDialog
    v-if="modem && isPhysicalModem && modem.sim.identifier"
    v-model:open="physicalReminderOpen"
    :profile-name="physicalProfileName"
    :reminder="modem.sim.reminder"
    :saving="physicalReminderSaving"
    :deleting="physicalReminderDeleting"
    @save="updatePhysicalReminder"
    @clear="updatePhysicalReminder()"
  />

  <DraggableFab
    v-if="modem && isEsimModem"
    class="lg:hidden"
    :ariaLabel="t('modemDetail.esim.installButton')"
    :title="t('modemDetail.esim.installButton')"
    :disabled="isInstallDisabled"
    @click="openInstallDialog"
  >
    <Download class="size-5" />
  </DraggableFab>

  <EsimInstallDialog
    v-if="installDialogOpen"
    v-model:open="installDialogOpen"
    :allow-transfer="canTransferEsim"
    :ses="installElements"
    @confirm="installProfile"
    @discover="openDiscoverDialog"
    @transfer="
      (seId) => {
        remoteTransfer = false
        openTransferDialog(seId)
      }
    "
    @remote-transfer="
      (seId) => {
        remoteTransfer = true
        openTransferDialog(seId)
      }
    "
  />

  <EsimTransferDialog
    v-if="canTransferEsim"
    v-model:open="transferDialogOpen"
    :modem-id="modemId"
    :target-se-id="transferSEID"
    :remote="remoteTransfer"
    @settled="refreshAfterTransfer"
  />

  <EsimDiscoverDialog
    v-model:open="discoverDialogOpen"
    v-model:selected-index="selectedDiscoverIndex"
    :options="discoverOptions"
    :is-loading="isDiscoverLoading"
    :has-selection="hasDiscoverSelection"
    @confirm="confirmDiscoverSelection"
  />

  <EsimDownloadProgressModal
    :open="isProgressModalOpen"
    :title="progressTitle"
    :stage-label="stageLabel"
    :progress="progress"
    :cancel-label="t('modemDetail.actions.cancel')"
    @cancel="cancelDownload"
  />

  <EsimDownloadPreviewModal
    :open="isPreviewModalOpen"
    :title="t('modemDetail.esim.downloadPreviewTitle')"
    :hint="t('modemDetail.esim.downloadPreviewHint')"
    :profile="previewProfile"
    :confirm-label="t('modemDetail.actions.confirm')"
    :cancel-label="t('modemDetail.actions.cancel')"
    @confirm="confirmPreview(true)"
    @cancel="confirmPreview(false)"
  />

  <EsimDownloadConfirmationModal
    v-model:code="confirmationCode"
    :open="isConfirmationModalOpen"
    :title="confirmationTitle"
    :hint="confirmationHint"
    :placeholder="confirmationPlaceholder"
    :confirm-label="t('modemDetail.actions.confirm')"
    :cancel-label="t('modemDetail.actions.cancel')"
    @submit="submitConfirmationCode(confirmationCode)"
    @cancel="cancelDownload"
  />

  <EsimDownloadResultModal
    v-if="downloadResult"
    v-bind="downloadResult"
    :open="isResultModalOpen"
    :confirm-label="t('modemDetail.actions.confirm')"
    @confirm="closeDownloadDialog"
  />
</template>
