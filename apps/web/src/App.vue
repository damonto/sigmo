<script setup lang="ts">
import { onUnmounted, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterView } from 'vue-router'
import { toast } from 'vue-sonner'
import 'vue-sonner/style.css'

import DiscardChangesDialog from '@/components/DiscardChangesDialog.vue'
import EsimTransferRequestProvider from '@/components/esim/EsimTransferRequestProvider.vue'
import ModemCallProvider from '@/components/modem/ModemCallProvider.vue'
import { pageLoadFailed } from '@/lib/pageLoad'
import { Button } from '@/components/ui/button'
import { Toaster } from '@/components/ui/sonner'
import { useAppUpdate } from '@/composables/useAppUpdate'
import { isApiError } from '@/lib/apiProblem'
import { localizeErrorMessage } from '@/lib/errorHandler'

const { t } = useI18n()
const reloadPage = () => window.location.reload()
const update = useAppUpdate()
watch(update.failure, (failure) => {
  if (!failure) return
  toast.error(
    failure.kind === 'timeout'
      ? t('settings.updates.recoveryTimedOut')
      : localizeErrorMessage(
          isApiError(failure.error) ? failure.error : undefined,
          t('settings.updates.monitorFailed'),
        ),
  )
})
onUnmounted(update.dispose)
</script>

<template>
  <ModemCallProvider>
    <EsimTransferRequestProvider>
      <RouterView />
    </EsimTransferRequestProvider>
  </ModemCallProvider>
  <aside
    v-if="pageLoadFailed"
    role="alert"
    class="fixed inset-x-3 top-4 z-50 mx-auto flex max-w-xl flex-wrap items-center gap-3 rounded-lg border bg-background p-4 shadow-lg"
  >
    <p class="w-full text-sm">{{ t('http.preload') }}</p>
    <Button
      size="sm"
      variant="outline"
      @click="pageLoadFailed = false"
      >{{ t('http.later') }}</Button
    >
    <Button
      size="sm"
      @click="reloadPage"
      >{{ t('http.reload') }}</Button
    >
  </aside>
  <DiscardChangesDialog />
  <Toaster
    position="top-center"
    rich-colors
  />
</template>
