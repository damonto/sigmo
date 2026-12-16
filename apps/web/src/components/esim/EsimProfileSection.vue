<script setup lang="ts">
import { computed } from 'vue'
import { EllipsisVertical } from '@lucide/vue'
import { useI18n } from 'vue-i18n'

import HistoryAssignments from '@/components/communication/HistoryAssignments.vue'
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Spinner } from '@/components/ui/spinner'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import ReminderDialog from '@/components/ReminderDialog.vue'
import ReminderBadge from '@/components/ReminderBadge.vue'
import ValidatedField from '@/components/ValidatedField.vue'
import EsimProfileAvatar from '@/components/esim/EsimProfileAvatar.vue'
import EsimProfileDetailsDialog from '@/components/esim/EsimProfileDetailsDialog.vue'
import AutomationScheduleBadge from '@/components/modem/AutomationScheduleBadge.vue'
import { useEsimProfileActions } from '@/composables/useEsimProfileActions'
import { automationLineKey } from '@/composables/useScheduledAutomations'
import { profilePLMN } from '@/lib/carrierLogo'
import { formatPhoneDisplay } from '@/lib/phoneNumberInput'
import type { ScheduledAutomation } from '@/types/automation'
import type { EsimProfile } from '@/types/esim'

const props = withDefaults(
  defineProps<{
    modemId: string
    /** Upcoming schedules keyed by secure element and ICCID. */
    automationSchedules?: ReadonlyMap<string, ScheduledAutomation>
    loading?: boolean
    refreshModem?: () => Promise<void>
    internetConnected?: boolean
    internetBusy?: boolean
    wifiCallingAvailable?: boolean
    wifiCallingEnabled?: boolean
    wifiCallingConnected?: boolean
    wifiCallingBusy?: boolean
    simPinAvailable?: boolean
    simPinProfileIccid?: string
    simApplicationAvailable?: boolean
    simApplicationProfileIccid?: string
  }>(),
  {
    loading: false,
    internetConnected: false,
    internetBusy: false,
    wifiCallingAvailable: false,
    wifiCallingEnabled: false,
    wifiCallingConnected: false,
    wifiCallingBusy: false,
    simPinAvailable: false,
    simPinProfileIccid: '',
    simApplicationAvailable: false,
    simApplicationProfileIccid: '',
  },
)
const emit = defineEmits<{
  (event: 'open-sim-pin'): void
  (event: 'open-automations', profile: EsimProfile): void
  (event: 'success', message: string): void
  (event: 'toggle-network', profile: EsimProfile, nextValue: boolean): void
  (event: 'toggle-wifi-calling', profile: EsimProfile, nextValue: boolean): void
  (event: 'edit-phone-number', profile: EsimProfile): void
  (event: 'profile-actions-open-change', profile: EsimProfile, open: boolean): void
  (event: 'open-sim-application', profile: EsimProfile): void
}>()
defineSlots<{
  actions?(): unknown
  summary?(): unknown
}>()
const profiles = defineModel<EsimProfile[]>('profiles', { required: true })
const { t } = useI18n()

const profileCount = computed(() => profiles.value.length)
const hasProfiles = computed(() => profiles.value.length > 0)
const isLoading = computed(() => props.loading)
const scheduledFor = (profile: EsimProfile) =>
  props.automationSchedules?.get(automationLineKey(profile.iccid, profile.seId))
const hasMultipleSEs = computed(
  () => new Set(profiles.value.map((profile) => profile.seId)).size > 1,
)
const profilesWithSchedules = computed(() =>
  profiles.value.map((profile) => ({ profile, automation: scheduledFor(profile) })),
)
const profileGroups = computed(() => {
  const groups = new Map<
    string,
    {
      id: string
      label: string
      eid?: string
      profiles: (typeof profilesWithSchedules.value)[number][]
    }
  >()
  for (const entry of profilesWithSchedules.value) {
    const { profile } = entry
    if (!groups.has(profile.seId)) {
      groups.set(profile.seId, {
        id: profile.seId,
        label: profile.seLabel,
        eid: profile.seEid,
        profiles: [],
      })
    }
    groups.get(profile.seId)?.profiles.push(entry)
  }
  return Array.from(groups.values())
})

const {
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
  RenameField,
  renameSubmitting,
} = useEsimProfileActions(props, profiles, (message) => emit('success', message))

const handleNetworkToggle = (profile: EsimProfile, nextValue: boolean) => {
  if (!profile.enabled || props.internetBusy) return
  emit('toggle-network', profile, nextValue)
}

const handleWiFiCallingToggle = (profile: EsimProfile, nextValue: boolean) => {
  if (!profile.enabled || props.wifiCallingBusy || !props.wifiCallingAvailable) return
  emit('toggle-wifi-calling', profile, nextValue)
}

const handlePhoneNumberClick = (profile: EsimProfile) => {
  if (!profile.enabled) return
  emit('edit-phone-number', profile)
}

const isProfileSimApplicationAvailable = (profile: EsimProfile) => {
  return (
    props.simApplicationAvailable &&
    profile.enabled &&
    profile.iccid === props.simApplicationProfileIccid
  )
}

const handleSimApplicationClick = (profile: EsimProfile) => {
  if (!isProfileSimApplicationAvailable(profile)) return
  emit('open-sim-application', profile)
}
</script>

<template>
  <HistoryAssignments
    v-if="historySource"
    :source-id="historySource"
  />
  <section class="space-y-3">
    <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
      <div class="flex items-center gap-2">
        <h2 class="text-sm font-semibold">{{ t('modemDetail.esim.listTitle') }}</h2>
        <Badge
          variant="outline"
          class="text-muted-foreground tabular-nums"
        >
          {{ isLoading ? '...' : profileCount }}
        </Badge>
      </div>
      <slot name="actions" />
    </div>

    <slot name="summary" />

    <div
      v-if="isLoading"
      class="space-y-3"
    >
      <div
        v-for="i in 3"
        :key="`esim-profile-skeleton-${i}`"
        class="flex items-center justify-between rounded-lg bg-card px-4 py-3 shadow-sm lg:rounded-none lg:border-t lg:px-0 lg:shadow-none"
      >
        <div class="flex min-w-0 items-center gap-3">
          <Skeleton class="h-11 w-11 shrink-0 rounded-md bg-muted/80" />
          <div class="flex min-w-0 flex-col gap-1.5">
            <Skeleton class="h-4 w-28 rounded bg-muted/60" />
            <Skeleton class="h-3.5 w-40 rounded bg-muted/40" />
          </div>
        </div>
        <Skeleton class="h-6 w-11 rounded-full bg-muted/60" />
      </div>
    </div>

    <div
      v-else-if="!hasProfiles"
      class="rounded-lg border border-dashed border-border p-4 text-sm text-muted-foreground"
    >
      {{ t('modemDetail.esim.noProfiles') }}
    </div>

    <div
      v-else
      class="space-y-4"
    >
      <div
        v-for="group in profileGroups"
        :key="group.id"
        class="space-y-2 lg:space-y-0"
      >
        <div
          v-if="hasMultipleSEs"
          class="flex min-w-0 items-center justify-between gap-3 px-1 lg:pb-2"
        >
          <p class="min-w-0 truncate text-xs font-semibold text-muted-foreground">
            {{ group.label }}: {{ group.eid || 'N/A' }}
          </p>
          <Badge
            variant="outline"
            class="shrink-0 text-[10px]"
          >
            {{ group.profiles.length }}
          </Badge>
        </div>
        <div
          v-for="{ profile, automation } in group.profiles"
          :key="profile.id"
          class="rounded-lg border bg-card px-4 py-3 shadow-sm transition lg:rounded-none lg:border-x-0 lg:border-b-0 lg:border-t-border lg:bg-transparent lg:px-0 lg:shadow-none"
          :class="profile.enabled ? 'border-primary/40 bg-primary/5' : 'border-transparent'"
        >
          <div class="flex items-center justify-between gap-3">
            <div class="flex min-w-0 items-center gap-3">
              <EsimProfileAvatar
                :name="profile.name"
                :icon="profile.logoUrl"
                :plmn="profilePLMN(profile.profileOwner)"
                :region-code="profile.regionCode"
              />
              <div class="min-w-0">
                <p class="truncate text-sm font-semibold text-foreground">
                  {{ profile.name }}
                </p>
                <p class="truncate text-xs text-muted-foreground">
                  {{
                    formatPhoneDisplay(profile.number ?? '') || t('modemDetail.esim.lineNoNumber')
                  }}
                </p>
              </div>
            </div>

            <div class="flex items-center gap-3">
              <Switch
                :model-value="profile.enabled"
                @update:model-value="(nextValue) => nextValue && openDialog('enable', profile)"
              />

              <DropdownMenu
                @update:open="(open) => emit('profile-actions-open-change', profile, open)"
              >
                <DropdownMenuTrigger as-child>
                  <Button
                    variant="ghost"
                    size="icon"
                    type="button"
                    aria-label="Profile actions"
                  >
                    <EllipsisVertical class="size-4" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent
                  align="end"
                  class="w-56"
                >
                  <DropdownMenuItem @click="openDialog('reminder', profile)">
                    {{ t('modemDetail.reminder.title') }}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem @click="emit('open-automations', profile)">
                    {{ t('automation.title') }}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <template v-if="profile.enabled">
                    <DropdownMenuItem
                      class="justify-between gap-4"
                      :disabled="props.internetBusy"
                      @click="handleNetworkToggle(profile, !props.internetConnected)"
                    >
                      <span>{{ t('modemDetail.settings.networkTitle') }}</span>
                      <Switch
                        :model-value="props.internetConnected"
                        :disabled="props.internetBusy"
                        @click.stop
                        @update:model-value="(nextValue) => handleNetworkToggle(profile, nextValue)"
                      />
                    </DropdownMenuItem>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem
                      v-if="props.wifiCallingAvailable"
                      class="justify-between gap-4"
                      :disabled="props.wifiCallingBusy"
                      @click="
                        handleWiFiCallingToggle(
                          profile,
                          !(props.wifiCallingEnabled && props.wifiCallingConnected),
                        )
                      "
                    >
                      <span>{{ t('modemDetail.settings.wifiCallingTitle') }}</span>
                      <Spinner
                        v-if="props.wifiCallingBusy"
                        data-testid="wifi-calling-quick-action-loading"
                        class="size-4 text-muted-foreground"
                      />
                      <Switch
                        v-else
                        :model-value="props.wifiCallingEnabled && props.wifiCallingConnected"
                        :disabled="props.wifiCallingBusy"
                        @click.stop
                        @update:model-value="
                          (nextValue) => handleWiFiCallingToggle(profile, nextValue)
                        "
                      />
                    </DropdownMenuItem>
                    <DropdownMenuSeparator v-if="props.wifiCallingAvailable" />
                    <DropdownMenuItem @click="handlePhoneNumberClick(profile)">
                      {{ t('modemDetail.settings.msisdnTitle') }}
                    </DropdownMenuItem>
                    <template
                      v-if="props.simPinAvailable && props.simPinProfileIccid === profile.iccid"
                    >
                      <DropdownMenuSeparator />
                      <DropdownMenuItem @click="emit('open-sim-pin')">{{
                        t('simPin.title')
                      }}</DropdownMenuItem>
                    </template>
                    <DropdownMenuSeparator v-if="isProfileSimApplicationAvailable(profile)" />
                    <DropdownMenuItem
                      v-if="isProfileSimApplicationAvailable(profile)"
                      @click="handleSimApplicationClick(profile)"
                    >
                      {{ t('modemDetail.simApplication.title') }}
                    </DropdownMenuItem>
                    <DropdownMenuSeparator />
                  </template>
                  <DropdownMenuItem @click="openDialog('details', profile)">
                    {{ t('modemDetail.actions.viewDetails') }}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem @click="openDialog('rename', profile)">
                    {{ t('modemDetail.actions.rename') }}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    :disabled="profile.enabled"
                    :class="profile.enabled ? 'text-muted-foreground' : 'text-destructive'"
                    @click="openDialog('delete', profile)"
                  >
                    {{ t('modemDetail.actions.delete') }}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>
          <div
            v-if="profile.reminder || automation"
            class="mt-3 flex flex-wrap items-center gap-1.5 border-t border-border/60 pt-2"
          >
            <ReminderBadge
              v-if="profile.reminder"
              :reminder="profile.reminder"
              :profile-name="profile.name"
              @edit="openDialog('reminder', profile)"
            />
            <AutomationScheduleBadge
              v-if="automation"
              :automation="automation"
              @edit="emit('open-automations', profile)"
            />
          </div>
        </div>
      </div>
    </div>
  </section>

  <ReminderDialog
    v-if="action === 'reminder' && selected"
    :open="true"
    :profile-name="selected.name"
    :reminder="selected.reminder"
    :saving="pending === 'saveReminder'"
    :deleting="pending === 'clearReminder'"
    @save="updateReminder"
    @clear="updateReminder()"
    @update:open="(open) => !open && closeDialog()"
  />

  <AlertDialog
    :open="needsConfirmation"
    @update:open="(open) => !open && closeDialog()"
  >
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>{{ prompt }}</AlertDialogTitle>
        <AlertDialogDescription class="sr-only">{{ prompt }}</AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel :disabled="!!pending">
          {{ t('modemDetail.actions.cancel') }}
        </AlertDialogCancel>
        <Button
          :variant="action === 'delete' ? 'destructive' : 'default'"
          type="button"
          :disabled="!!pending"
          @click="confirmAction"
        >
          <Spinner
            v-if="pending"
            class="size-4"
          />
          {{ t('modemDetail.actions.confirm') }}
        </Button>
      </AlertDialogFooter>
    </AlertDialogContent>
  </AlertDialog>

  <Dialog
    :open="action === 'rename'"
    @update:open="(open) => !open && closeDialog()"
  >
    <DialogContent
      class="sm:max-w-sm"
      :show-close-button="!renameSubmitting"
    >
      <DialogHeader>
        <DialogTitle>{{ t('modemDetail.actions.rename') }}</DialogTitle>
        <DialogDescription class="sr-only">
          {{ t('modemDetail.esim.nickname') }}
        </DialogDescription>
      </DialogHeader>
      <form
        class="space-y-4"
        @submit.prevent="renameForm.handleSubmit"
      >
        <RenameField
          v-slot="{ field }"
          name="name"
        >
          <ValidatedField
            v-slot="{ controlAttrs }"
            :label="t('modemDetail.esim.nickname')"
            :meta="field.state.meta"
          >
            <Input
              v-bind="controlAttrs"
              :name="field.name"
              type="text"
              :placeholder="t('modemDetail.esim.nickname')"
              :model-value="field.state.value"
              :disabled="renameSubmitting"
              @update:model-value="(value) => field.handleChange(String(value))"
              @blur="field.handleBlur"
            />
          </ValidatedField>
        </RenameField>

        <DialogFooter class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Button
            type="submit"
            class="order-1 w-full sm:order-2"
            :disabled="renameSubmitting"
          >
            <span
              v-if="renameSubmitting"
              class="inline-flex items-center gap-2"
            >
              <Spinner class="size-4" />
              {{ t('modemDetail.actions.update') }}
            </span>
            <span v-else>{{ t('modemDetail.actions.update') }}</span>
          </Button>
          <Button
            variant="ghost"
            type="button"
            class="order-2 w-full sm:order-1"
            @click="closeDialog"
            :disabled="renameSubmitting"
          >
            {{ t('modemDetail.actions.cancel') }}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>

  <EsimProfileDetailsDialog
    :open="action === 'details'"
    :profile="selected ?? null"
    @update:open="(open) => !open && closeDialog()"
  />
</template>
