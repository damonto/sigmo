<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type { InternetAPNProfile } from '@/types/internet'

defineProps<{
  idPrefix: string
  placeholder: string
  required?: boolean
  disabled: boolean
}>()
const apn = defineModel<string>('apn', { required: true })
const profile = defineModel<InternetAPNProfile>('profile', { required: true })
const { t } = useI18n()

function field(key: keyof InternetAPNProfile) {
  return computed({
    get: () => profile.value[key],
    set: (value: string) => {
      profile.value = { ...profile.value, [key]: value }
    },
  })
}
const ipType = field('ipType')
const apnUsername = field('apnUsername')
const apnPassword = field('apnPassword')
const apnAuth = computed({
  get: () => profile.value.apnAuth || 'default',
  set: (value: string) => {
    profile.value = { ...profile.value, apnAuth: value === 'default' ? '' : value }
  },
})

const ipTypeOptions = computed(() => [
  { value: 'ipv4v6', label: 'IPv4v6' },
  { value: 'ipv4', label: 'IPv4' },
  { value: 'ipv6', label: 'IPv6' },
])
const authOptions = computed(() => [
  { value: 'default', label: t('modemDetail.settings.internetAuthDefault') },
  { value: 'none', label: t('modemDetail.settings.internetAuthNone') },
  { value: 'pap', label: 'PAP' },
  { value: 'chap', label: 'CHAP' },
  { value: 'pap|chap', label: 'PAP / CHAP' },
  { value: 'mschapv2', label: 'MS-CHAP v2' },
])
</script>

<template>
  <div class="space-y-4">
    <div class="space-y-2">
      <Label :for="`${idPrefix}-apn`">{{ t('modemDetail.settings.internetAPNLabel') }}</Label>
      <Input
        :id="`${idPrefix}-apn`"
        v-model="apn"
        maxlength="100"
        :disabled="disabled"
        :placeholder="placeholder"
        :required="required"
        :aria-invalid="required && !disabled && !apn.trim()"
      />
    </div>

    <div class="grid gap-3 sm:grid-cols-2">
      <div class="space-y-2">
        <Label :for="`${idPrefix}-ip-type`">
          {{ t('modemDetail.settings.internetIPTypeLabel') }}
        </Label>
        <Select
          v-model="ipType"
          :disabled="disabled"
        >
          <SelectTrigger
            :id="`${idPrefix}-ip-type`"
            class="w-full"
          >
            <SelectValue :placeholder="t('modemDetail.settings.internetIPTypePlaceholder')" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem
              v-for="option in ipTypeOptions"
              :key="option.value"
              :value="option.value"
            >
              {{ option.label }}
            </SelectItem>
          </SelectContent>
        </Select>
      </div>

      <div class="space-y-2">
        <Label :for="`${idPrefix}-apn-auth`">
          {{ t('modemDetail.settings.internetAPNAuthLabel') }}
        </Label>
        <Select
          v-model="apnAuth"
          :disabled="disabled"
        >
          <SelectTrigger
            :id="`${idPrefix}-apn-auth`"
            class="w-full"
          >
            <SelectValue :placeholder="t('modemDetail.settings.internetAPNAuthPlaceholder')" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem
              v-for="option in authOptions"
              :key="option.value"
              :value="option.value"
            >
              {{ option.label }}
            </SelectItem>
          </SelectContent>
        </Select>
      </div>

      <div class="space-y-2">
        <Label :for="`${idPrefix}-apn-username`">
          {{ t('modemDetail.settings.internetAPNUsernameLabel') }}
        </Label>
        <Input
          :id="`${idPrefix}-apn-username`"
          v-model="apnUsername"
          maxlength="100"
          :disabled="disabled"
          :placeholder="t('modemDetail.settings.internetAPNUsernamePlaceholder')"
        />
      </div>

      <div class="space-y-2">
        <Label :for="`${idPrefix}-apn-password`">
          {{ t('modemDetail.settings.internetAPNPasswordLabel') }}
        </Label>
        <Input
          :id="`${idPrefix}-apn-password`"
          v-model="apnPassword"
          maxlength="100"
          type="password"
          :disabled="disabled"
          :placeholder="t('modemDetail.settings.internetAPNPasswordPlaceholder')"
        />
      </div>
    </div>
  </div>
</template>
