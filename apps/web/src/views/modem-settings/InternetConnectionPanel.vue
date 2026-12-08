<script setup lang="ts">
import { computed } from 'vue'
import { CheckCircle2, CircleX, Globe2 } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'

import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { splitCustomDNS } from '@/types/internet'
import type {
  InternetConnectionPreferencesPayload,
  InternetConnectionResponse,
} from '@/types/internet'

const props = defineProps<{
  connection: InternetConnectionResponse | null
  isLoading: boolean
  isConnecting: boolean
  isDisconnecting: boolean
  isPreferencesUpdating: boolean
  isConnected: boolean
  canConnect: boolean
}>()
const emit = defineEmits<{
  (event: 'update-preferences', preferences: InternetConnectionPreferencesPayload): void
}>()
const apn = defineModel<string>('apn', { required: true })
const ipType = defineModel<string>('ipType', { required: true })
const apnUsername = defineModel<string>('apnUsername', { required: true })
const apnPassword = defineModel<string>('apnPassword', { required: true })
const apnAuth = defineModel<string>('apnAuth', { required: true })
const customDns = defineModel<string>('customDns', { required: true })
const defaultRoute = defineModel<boolean>('defaultRoute', { required: true })
const proxyEnabled = defineModel<boolean>('proxyEnabled', { required: true })
const alwaysOn = defineModel<boolean>('alwaysOn', { required: true })

const { t } = useI18n()

const isConnectionInputDisabled = computed(
  () => props.isLoading || props.isConnecting || props.isConnected,
)
const isPreferenceInputDisabled = computed(
  () =>
    props.isLoading || props.isConnecting || props.isDisconnecting || props.isPreferencesUpdating,
)
const statusLabel = computed(() => {
  if (props.isConnected) return t('modemDetail.settings.internetConnected')
  return t('modemDetail.settings.internetDisconnected')
})
const interfaceLabel = computed(
  () => props.connection?.interfaceName || t('modemDetail.settings.internetNone'),
)
const ipv4Label = computed(() => formatList(props.connection?.ipv4Addresses))
const ipv6Label = computed(() => formatList(props.connection?.ipv6Addresses))
const dnsLabel = computed(() => formatList(props.connection?.dns))
const customDNSServers = computed(() => splitCustomDNS(customDns.value))
const customDNSChanged = computed(
  () => customDNSServers.value.join(',') !== props.connection?.customDNS?.join(','),
)
const durationLabel = computed(() => formatDuration(props.connection?.durationSeconds ?? 0))
const txLabel = computed(() => formatBytes(props.connection?.txBytes ?? 0))
const rxLabel = computed(() => formatBytes(props.connection?.rxBytes ?? 0))
const bandwidthLabel = computed(() => {
  const tx = props.connection?.txBytes ?? 0
  const rx = props.connection?.rxBytes ?? 0
  return formatBytes(tx + rx)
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
const routeMetricLabel = computed(() => {
  const metric = props.connection?.routeMetric ?? 0
  if (metric === 0) return t('modemDetail.settings.internetNone')
  return String(metric)
})

type TogglePreference = Exclude<keyof InternetConnectionPreferencesPayload, 'customDNS'>

const updatePreference = (name: TogglePreference, value: boolean) => {
  if (!props.isConnected) {
    if (name === 'defaultRoute') defaultRoute.value = value
    if (name === 'proxyEnabled') proxyEnabled.value = value
    if (name === 'alwaysOn') alwaysOn.value = value
    return
  }
  emit('update-preferences', {
    defaultRoute: name === 'defaultRoute' ? value : defaultRoute.value,
    proxyEnabled: name === 'proxyEnabled' ? value : proxyEnabled.value,
    alwaysOn: name === 'alwaysOn' ? value : alwaysOn.value,
  })
}

const saveCustomDNS = () => {
  emit('update-preferences', {
    defaultRoute: defaultRoute.value,
    proxyEnabled: proxyEnabled.value,
    alwaysOn: alwaysOn.value,
    customDNS: customDNSServers.value,
  })
}

const formatList = (values?: string[]) => {
  if (!values || values.length === 0) return t('modemDetail.settings.internetNone')
  return values.join(', ')
}

const formatDuration = (seconds: number) => {
  const normalized = Math.max(0, Math.floor(seconds))
  const hours = Math.floor(normalized / 3600)
  const minutes = Math.floor((normalized % 3600) / 60)
  const remainingSeconds = normalized % 60
  if (hours > 0) {
    return `${hours}h ${minutes}m ${remainingSeconds}s`
  }
  if (minutes > 0) {
    return `${minutes}m ${remainingSeconds}s`
  }
  return `${remainingSeconds}s`
}

const formatBytes = (bytes: number) => {
  const normalized = Math.max(0, bytes)
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = normalized
  let unitIndex = 0
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024
    unitIndex += 1
  }
  if (unitIndex === 0) return `${value} ${units[unitIndex]}`
  return `${value.toFixed(1)} ${units[unitIndex]}`
}
</script>

<template>
  <div class="space-y-3">
    <Card
      class="overflow-hidden py-0 shadow-sm"
      :class="
        props.isConnected
          ? 'border-emerald-500/20 bg-emerald-50/40 dark:bg-emerald-950/10'
          : 'border-primary/10 bg-card'
      "
    >
      <CardContent class="p-0">
        <div class="flex items-start gap-3 border-b border-border/70 p-4">
          <div
            class="relative flex size-11 shrink-0 items-center justify-center rounded-full"
            :class="
              props.isConnected
                ? 'bg-emerald-500/10 text-emerald-600'
                : 'bg-primary/10 text-primary'
            "
          >
            <Globe2 class="size-6" />
            <span
              class="absolute -bottom-0.5 -right-0.5 flex size-4 items-center justify-center rounded-full border-2 border-card"
              :class="
                props.isConnected
                  ? 'bg-emerald-500 text-white'
                  : 'bg-primary text-primary-foreground'
              "
            >
              <CheckCircle2 v-if="props.isConnected" class="size-3" />
              <CircleX v-else class="size-3" />
            </span>
          </div>
          <div class="min-w-0 flex-1">
            <p
              class="text-base font-semibold"
              :class="props.isConnected ? 'text-emerald-600' : 'text-primary'"
            >
              {{ statusLabel }}
            </p>
          </div>
        </div>

        <div class="grid grid-cols-3 divide-x divide-border/70 px-2 py-3 text-center text-sm">
          <div class="min-w-0 px-2">
            <p class="truncate text-xs font-medium text-muted-foreground">
              {{ t('modemDetail.settings.internetInterface') }}
            </p>
            <p class="mt-1 truncate font-semibold text-foreground">
              {{ interfaceLabel }}
            </p>
          </div>
          <div class="min-w-0 px-2">
            <p class="truncate text-xs font-medium text-muted-foreground">
              {{ t('modemDetail.settings.internetDuration') }}
            </p>
            <p class="mt-1 truncate font-semibold text-foreground">
              {{ durationLabel }}
            </p>
          </div>
          <div class="min-w-0 px-2">
            <p class="truncate text-xs font-medium text-muted-foreground">
              {{ t('modemDetail.settings.internetBandwidth') }}
            </p>
            <p class="mt-1 truncate font-semibold text-foreground" :title="bandwidthLabel">
              {{ bandwidthLabel }}
            </p>
          </div>
        </div>
      </CardContent>
    </Card>

    <Card class="gap-4 border-0 py-4 shadow-sm">
      <CardHeader class="px-4">
        <CardTitle class="text-base">
          {{ t('modemDetail.settings.internetAPNLabel') }}
        </CardTitle>
      </CardHeader>
      <CardContent class="space-y-4 px-4">
        <div class="space-y-2">
          <Label for="modem-internet-apn">{{ t('modemDetail.settings.internetAPNLabel') }}</Label>
          <Input
            id="modem-internet-apn"
            v-model="apn"
            :disabled="isConnectionInputDisabled"
            :placeholder="t('modemDetail.settings.internetAPNPlaceholder')"
          />
        </div>

        <div class="grid gap-3 sm:grid-cols-2">
          <div class="space-y-2">
            <Label for="modem-internet-ip-type">
              {{ t('modemDetail.settings.internetIPTypeLabel') }}
            </Label>
            <Select v-model="ipType" :disabled="isConnectionInputDisabled">
              <SelectTrigger id="modem-internet-ip-type" class="w-full">
                <SelectValue
                  :placeholder="t('modemDetail.settings.internetIPTypePlaceholder')"
                />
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
            <Label for="modem-internet-apn-auth">
              {{ t('modemDetail.settings.internetAPNAuthLabel') }}
            </Label>
            <Select v-model="apnAuth" :disabled="isConnectionInputDisabled">
              <SelectTrigger id="modem-internet-apn-auth" class="w-full">
                <SelectValue
                  :placeholder="t('modemDetail.settings.internetAPNAuthPlaceholder')"
                />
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
            <Label for="modem-internet-apn-username">
              {{ t('modemDetail.settings.internetAPNUsernameLabel') }}
            </Label>
            <Input
              id="modem-internet-apn-username"
              v-model="apnUsername"
              :disabled="isConnectionInputDisabled"
              :placeholder="t('modemDetail.settings.internetAPNUsernamePlaceholder')"
            />
          </div>

          <div class="space-y-2">
            <Label for="modem-internet-apn-password">
              {{ t('modemDetail.settings.internetAPNPasswordLabel') }}
            </Label>
            <Input
              id="modem-internet-apn-password"
              v-model="apnPassword"
              type="password"
              :disabled="isConnectionInputDisabled"
              :placeholder="t('modemDetail.settings.internetAPNPasswordPlaceholder')"
            />
          </div>
        </div>
      </CardContent>
    </Card>

    <Card class="gap-4 border-0 py-4 shadow-sm">
      <CardHeader class="px-4">
        <CardTitle class="text-base">
          {{ t('modemDetail.settings.internetPreferencesTitle') }}
        </CardTitle>
      </CardHeader>
      <CardContent class="space-y-4 px-4">
        <div class="space-y-2">
          <div class="flex items-center justify-between gap-3">
            <div class="min-w-0 flex-1 space-y-1">
              <Label for="modem-internet-default-route">
                {{ t('modemDetail.settings.internetDefaultRouteLabel') }}
              </Label>
              <p class="text-xs leading-5 text-muted-foreground">
                {{ t('modemDetail.settings.internetDefaultRouteDescription') }}
              </p>
            </div>
            <Switch
              id="modem-internet-default-route"
              :model-value="defaultRoute"
              :disabled="isPreferenceInputDisabled"
              @update:model-value="updatePreference('defaultRoute', $event === true)"
            />
          </div>
        </div>

        <div class="space-y-2">
          <div class="flex items-center justify-between gap-3">
            <div class="min-w-0 flex-1 space-y-1">
              <Label for="modem-internet-proxy">
                {{ t('modemDetail.settings.internetProxyLabel') }}
              </Label>
              <p class="text-xs leading-5 text-muted-foreground">
                {{ t('modemDetail.settings.internetProxyDescription') }}
              </p>
            </div>
            <Switch
              id="modem-internet-proxy"
              :model-value="proxyEnabled"
              :disabled="isPreferenceInputDisabled"
              @update:model-value="updatePreference('proxyEnabled', $event === true)"
            />
          </div>
        </div>

        <div class="space-y-2">
          <div class="flex items-center justify-between gap-3">
            <div class="min-w-0 flex-1 space-y-1">
              <Label for="modem-internet-always-on">
                {{ t('modemDetail.settings.internetAlwaysOnLabel') }}
              </Label>
              <p class="text-xs leading-5 text-muted-foreground">
                {{ t('modemDetail.settings.internetAlwaysOnDescription') }}
              </p>
            </div>
            <Switch
              id="modem-internet-always-on"
              :model-value="alwaysOn"
              :disabled="isPreferenceInputDisabled"
              @update:model-value="updatePreference('alwaysOn', $event === true)"
            />
          </div>
        </div>
        <div class="space-y-2">
          <Label for="modem-internet-custom-dns">
            {{ t('modemDetail.settings.internetCustomDNSLabel') }}
          </Label>
          <div class="flex items-center gap-2">
            <Input
              id="modem-internet-custom-dns"
              v-model="customDns"
              class="min-w-0"
              :disabled="isPreferenceInputDisabled"
              autocapitalize="none"
              autocomplete="off"
              :spellcheck="false"
              placeholder="1.1.1.1, 2606:4700:4700::1111"
              aria-describedby="modem-internet-custom-dns-hint"
            />
            <Button
              v-if="props.isConnected"
              type="button"
              variant="outline"
              size="sm"
              :disabled="isPreferenceInputDisabled || !customDNSChanged"
              @click="saveCustomDNS"
            >
              {{ t('modemDetail.settings.internetCustomDNSSave') }}
            </Button>
          </div>
          <p
            id="modem-internet-custom-dns-hint"
            class="text-xs leading-5 text-muted-foreground"
          >
            {{ t('modemDetail.settings.internetCustomDNSDescription') }}
          </p>
        </div>
      </CardContent>
    </Card>

    <Card class="gap-4 border-0 py-4 shadow-sm">
      <CardHeader class="px-4">
        <CardTitle class="text-base">
          {{ t('modemDetail.settings.internetIPInfoTitle') }}
        </CardTitle>
      </CardHeader>
      <CardContent class="space-y-2 px-4">
        <div class="space-y-2 text-sm">
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{
              t('modemDetail.settings.internetInterface')
            }}</span>
            <span class="break-all text-right font-medium text-foreground">
              {{ interfaceLabel }}
            </span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{ t('modemDetail.settings.internetIPv4') }}</span>
            <span class="break-all text-right font-medium text-foreground">{{ ipv4Label }}</span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{ t('modemDetail.settings.internetIPv6') }}</span>
            <span class="break-all text-right font-medium text-foreground">{{ ipv6Label }}</span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{ t('modemDetail.settings.internetDNS') }}</span>
            <span class="break-all text-right font-medium text-foreground">{{ dnsLabel }}</span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{
              t('modemDetail.settings.internetDuration')
            }}</span>
            <span class="font-medium text-foreground">{{ durationLabel }}</span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{ t('modemDetail.settings.internetTX') }}</span>
            <span class="font-medium text-foreground">{{ txLabel }}</span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{ t('modemDetail.settings.internetRX') }}</span>
            <span class="font-medium text-foreground">{{ rxLabel }}</span>
          </div>
          <div class="flex items-center justify-between gap-4">
            <span class="text-muted-foreground">{{
              t('modemDetail.settings.internetRouteMetric')
            }}</span>
            <span class="font-medium text-foreground">{{ routeMetricLabel }}</span>
          </div>
        </div>
      </CardContent>
    </Card>
  </div>
</template>
