<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'

import ModemSettingsHeader from '@/components/modem/settings/ModemSettingsHeader.vue'
import ModemSettingsShell from '@/components/modem/settings/ModemSettingsShell.vue'
import { Button } from '@/components/ui/button'
import { useNavigationGuard } from '@/composables/useNavigationGuard'
import { useFeedbackBanner } from '@/composables/useFeedbackBanner'
import { useModemDeviceSettings } from '@/composables/useModemDeviceSettings'
import DeviceSettingsPanel from '@/views/modem-settings/DeviceSettingsPanel.vue'

const route = useRoute()
const { t } = useI18n()

const modemId = computed(() => (typeof route.params.id === 'string' ? route.params.id : ''))
const { showFeedback } = useFeedbackBanner()

const {
  isDirty,
  settingsUnavailable,
  retrySettings,
  settingsAlias,
  settingsMss,
  isSettingsLoading,
  isSettingsUpdating,
  isMssValid,
  handleSettingsUpdate,
} = useModemDeviceSettings({
  modemId,
  onSuccess: showFeedback,
})
useNavigationGuard(
  () => isSettingsUpdating.value,
  () => isDirty.value,
)
</script>

<template>
  <ModemSettingsShell>
    <ModemSettingsHeader
      :title="t('modemDetail.settings.deviceTitle')"
      :subtitle="t('modemDetail.settings.deviceCategoryDescription')"
      :back-to="{ name: 'modem-settings', params: { id: modemId } }"
    />

    <section
      v-if="settingsUnavailable"
      class="space-y-3 rounded-xl bg-card p-4 shadow-sm"
    >
      <p
        role="alert"
        class="text-sm text-destructive"
      >
        {{ t('modemDetail.settings.deviceLoadFailed') }}
      </p>
      <Button
        type="button"
        variant="outline"
        size="sm"
        @click="retrySettings"
      >
        {{ t('modemDetail.actions.retry') }}
      </Button>
    </section>
    <DeviceSettingsPanel
      v-else
      v-model:alias="settingsAlias"
      v-model:mss="settingsMss"
      :is-loading="isSettingsLoading"
      :is-updating="isSettingsUpdating"
      :is-valid="isMssValid"
      @update="handleSettingsUpdate"
    />
  </ModemSettingsShell>
</template>
