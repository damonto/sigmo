<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

import CopyIdentifierButton from '@/components/modem/CopyIdentifierButton.vue'
import { Button } from '@/components/ui/button'
import { useEsimDownloadRecord } from '@/composables/useEsimDownloadRecord'
import { formatReminderTimestamp } from '@/lib/datetime'

const props = defineProps<{ iccid: string }>()
const { t, locale } = useI18n()
const { record, failed, retry } = useEsimDownloadRecord(() => props.iccid)
const rows = computed(() => {
  if (!record.value) return []
  const { name, iccid, smdp, matchingId, confirmationCode, downloadedAt } = record.value
  return [
    { label: t('modemDetail.esim.displayName'), value: name },
    { label: t('modemDetail.esim.iccid'), value: iccid },
    { label: t('modemDetail.esim.smdp'), value: smdp },
    { label: t('esimRecords.matchingId'), value: matchingId },
    { label: t('modemDetail.esim.confirmationCode'), value: confirmationCode },
    {
      label: t('esimRecords.downloadedAt'),
      value: downloadedAt,
      display: formatReminderTimestamp(downloadedAt, locale.value),
    },
  ]
})
</script>

<template>
  <div
    v-if="failed"
    role="alert"
    class="flex items-center justify-between gap-2 text-sm"
  >
    {{ t('esimRecords.loadFailed') }}
    <Button
      variant="outline"
      size="sm"
      @click="retry"
      >{{ t('esimRecords.retry') }}</Button
    >
  </div>
  <p
    v-else-if="!record"
    role="status"
    class="text-sm text-muted-foreground"
  >
    {{ record === null ? t('esimRecords.missing') : t('modemDetail.actions.loading') }}
  </p>
  <dl
    v-else
    class="grid gap-3 text-sm"
  >
    <div
      v-for="row in rows"
      :key="row.label"
      class="flex items-center justify-between gap-4"
    >
      <dt class="shrink-0 text-muted-foreground">{{ row.label }}</dt>
      <dd class="flex min-w-0 items-center gap-1 text-right">
        <span class="font-mono wrap-anywhere">{{
          row.display || row.value || t('esimRecords.notProvided')
        }}</span>
        <CopyIdentifierButton
          v-if="row.value"
          :field="row.label"
          :value="row.value"
        />
      </dd>
    </div>
  </dl>
</template>
