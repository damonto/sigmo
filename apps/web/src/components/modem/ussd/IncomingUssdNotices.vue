<script setup lang="ts">
import { useI18n } from 'vue-i18n'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useIncomingUssdNotices } from '@/composables/useIncomingUssdNotices'

const props = defineProps<{ modemId: string; profileId: string }>()
const { t } = useI18n()
const { notices, drafts, sending, respond } = useIncomingUssdNotices(props)
</script>

<template>
  <section
    v-if="notices.length"
    class="max-h-64 space-y-3 overflow-auto rounded-lg border p-3"
  >
    <h2 class="font-medium">{{ t('modemDetail.calls.ussdTitle') }}</h2>
    <div
      v-for="notice in notices"
      :key="notice.id"
      class="space-y-2"
    >
      <p class="whitespace-pre-wrap">{{ notice.text }}</p>
      <form
        v-if="notice.replyAllowed"
        class="flex gap-2"
        @submit.prevent="respond(notice)"
      >
        <Input
          v-model="drafts[notice.id]"
          :aria-label="t('modemDetail.calls.ussdPlaceholder')"
        />
        <Button
          type="submit"
          :disabled="!!sending || !drafts[notice.id]?.trim()"
          >{{ t('modemDetail.ussd.send') }}</Button
        >
      </form>
    </div>
  </section>
</template>
