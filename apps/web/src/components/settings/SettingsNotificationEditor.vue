<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'

import SettingsField from '@/components/settings/SettingsField.vue'
import SettingsKeyValueField from '@/components/settings/SettingsKeyValueField.vue'
import SettingsSaveButton from '@/components/settings/SettingsSaveButton.vue'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type { SettingsChannel, SettingsChannelInput, SettingsChannelSchema } from '@/types/settings'

const props = defineProps<{
  channel?: SettingsChannel
  channels: Record<string, SettingsChannel>
  schemas: SettingsChannelSchema[]
  saving: boolean
}>()

const emit = defineEmits<{
  close: []
  save: [type: string, payload: SettingsChannelInput]
}>()

type FieldValue = string | number | boolean | string[] | Record<string, string>

const { t, te } = useI18n()
const schemaText = (text: string) => (te(text) ? t(text) : text)
const type = ref(props.channel?.type ?? '')
const name = ref(props.channel?.name ?? '')
const providerFields: Record<string, FieldValue> = { ...props.channel }
delete providerFields.name
delete providerFields.type
delete providerFields.enabled
const fields = ref(providerFields)
const schema = computed(() => props.schemas.find((candidate) => candidate.key === type.value))
const fieldValue = (field: SettingsChannelSchema['fields'][number]) =>
  fields.value[field.key] ?? (field.control === 'select' ? field.options?.[0]?.value : undefined)

const chooseType = (value: unknown) => {
  if (props.channel || value === type.value) return
  const provider = props.schemas.find((candidate) => candidate.key === value)
  if (!provider) return
  type.value = provider.key
  const base = schemaText(provider.label)
  const existing = Object.values(props.channels).filter((channel) => channel.type === provider.key)
  let suffix = existing.length + 1
  let candidate = suffix === 1 ? base : `${base} ${suffix}`
  while (existing.some((channel) => channel.name === candidate)) {
    suffix += 1
    candidate = `${base} ${suffix}`
  }
  name.value = candidate
  fields.value = {}
}

const setField = (key: string, value: unknown) => {
  if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') {
    fields.value[key] = value
  } else if (
    Array.isArray(value) &&
    value.every((item): item is string => typeof item === 'string')
  ) {
    fields.value[key] = value
  }
}

const close = (open: boolean) => {
  if (!open && !props.saving) emit('close')
}

const save = () => {
  if (schema.value && name.value.trim() && !props.saving) {
    emit('save', type.value, { ...fields.value, name: name.value.trim() })
  }
}
</script>

<template>
  <Dialog
    :open="true"
    @update:open="close"
  >
    <DialogContent
      :show-close-button="!saving"
      class="max-h-[90dvh] overflow-y-auto sm:max-w-xl"
    >
      <DialogHeader>
        <DialogTitle>{{ t(channel ? 'settings.editChannel' : 'settings.addChannel') }}</DialogTitle>
        <DialogDescription :class="{ 'sr-only': !channel }">
          {{ channel ? schemaText(schema?.label ?? type) : t('settings.notificationDescription') }}
        </DialogDescription>
      </DialogHeader>
      <div class="space-y-4">
        <div
          v-if="!channel"
          class="space-y-2"
        >
          <Label for="settings-channel-type">{{ t('settings.channelType') }}</Label>
          <Select
            :model-value="type"
            :disabled="saving"
            @update:model-value="chooseType"
          >
            <SelectTrigger
              id="settings-channel-type"
              class="w-full"
            >
              <SelectValue :placeholder="t('settings.chooseChannelType')" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem
                v-for="provider in schemas"
                :key="provider.key"
                :value="provider.key"
              >
                {{ schemaText(provider.label) }}
              </SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div
          v-if="schema"
          class="space-y-2"
        >
          <Label for="settings-channel-name">{{ t('settings.channelName') }}</Label>
          <Input
            id="settings-channel-name"
            v-model="name"
            :disabled="saving"
          />
        </div>
        <div
          v-for="field in schema?.fields"
          :key="`${type}:${field.key}`"
          :data-field="field.key"
        >
          <SettingsKeyValueField
            v-if="field.control === 'keyValue'"
            :field="field"
            :model-value="fieldValue(field)"
            :disabled="saving"
            @update:model-value="fields[field.key] = $event"
          />
          <SettingsField
            v-else
            :id="`settings-channel-${field.key}`"
            :field="field"
            :model-value="fieldValue(field)"
            :disabled="saving"
            @update:model-value="setField(field.key, $event)"
          />
        </div>
        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            :disabled="saving"
            @click="close(false)"
          >
            {{ t('settings.cancel') }}
          </Button>
          <SettingsSaveButton
            id="settings-channel-save"
            :disabled="saving || !schema || !name.trim()"
            :saving="saving"
            @save="save"
          />
        </DialogFooter>
      </div>
    </DialogContent>
  </Dialog>
</template>
