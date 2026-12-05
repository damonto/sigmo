<script setup lang="ts">
import { useI18n } from 'vue-i18n'

import { Checkbox } from '@/components/ui/checkbox'
import { Label } from '@/components/ui/label'
import type { SettingsChannelOption } from '@/types/settings'

const props = defineProps<{
  id: string
  channels: SettingsChannelOption[]
  disabled?: boolean
}>()

const selected = defineModel<string[]>({ required: true })
const { t, te } = useI18n()

const toggleChannel = (channel: string, checked: boolean) => {
  if (props.disabled) return
  selected.value = checked
    ? [...new Set([...selected.value, channel])].sort()
    : selected.value.filter((item) => item !== channel)
}
</script>

<template>
  <div
    v-if="channels.length > 0"
    class="grid gap-3 sm:grid-cols-3"
  >
    <div
      v-for="channel in channels"
      :key="channel.id"
      class="flex items-center gap-2"
    >
      <Checkbox
        :id="`${id}-${channel.id}`"
        :model-value="selected.includes(channel.id)"
        :disabled="disabled"
        @update:model-value="toggleChannel(channel.id, $event === true)"
      />
      <Label
        :for="`${id}-${channel.id}`"
        class="cursor-pointer text-sm font-normal"
      >
        {{ channel.name }}
        <span class="block text-xs text-muted-foreground">
          {{ te(channel.typeLabel) ? t(channel.typeLabel) : channel.typeLabel }}
          <template v-if="!channel.enabled"> · {{ t('settings.channelDisabled') }}</template>
        </span>
      </Label>
    </div>
  </div>
  <p
    v-else
    class="text-xs text-muted-foreground"
  >
    {{ t('settings.noConfiguredChannels') }}
  </p>
</template>
