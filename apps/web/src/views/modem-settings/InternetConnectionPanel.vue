<script setup lang="ts">
import { computed } from 'vue'
import { CheckCircle2, CircleX, Globe2 } from '@lucide/vue'
import { useI18n } from 'vue-i18n'

import InternetAPNFields from './InternetAPNFields.vue'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { formatByteSize } from '@/lib/formatByteSize'
import { splitCustomDNS } from '@/types/internet'
import type {
  InternetAPNProfile,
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
const primaryProfile = defineModel<InternetAPNProfile>('primaryProfile', { required: true })
const secondaryProfile = defineModel<InternetAPNProfile>('secondaryProfile')
const secondaryApn = defineModel<string>('secondaryApn', { required: true })
const dualDial = defineModel<boolean>('dualDial', { required: true })
const customDns = defineModel<string>('customDns', { required: true })
const defaultRoute = defineModel<boolean>('defaultRoute', { required: true })
const proxyEnabled = defineModel<boolean>('proxyEnabled', { required: true })
const alwaysOn = defineModel<boolean>('alwaysOn', { required: true })

const { t } = useI18n()

const initialAPNTab = computed(() => {
  if (props.isConnected) return 'primary'
  return !props.connection?.dualDialEnabled || !secondaryApn.value.trim() ? 'secondary' : 'primary'
})

const isConnectionInputDisabled = computed(
  () => props.isConnected || isPreferenceInputDisabled.value,
)
const isPreferenceInputDisabled = computed(
  () =>
    props.isLoading || props.isConnecting || props.isDisconnecting || props.isPreferencesUpdating,
)
const statusLabel = computed(() => {
  if (props.isConnected) return t('modemDetail.settings.internetConnected')
  return t('modemDetail.settings.internetDisconnected')
})
const dualStatus = computed(() => (props.isConnected ? props.connection?.dualDial : undefined))
const onlinePaths = computed(() => {
  const dual = dualStatus.value
  return dual && [dual.primary, dual.secondary].filter((path) => path.connected)
})
const interfaceLabel = computed(() => {
  const names = onlinePaths.value?.map((path) => path.interfaceName).filter(Boolean)
  if (names) return formatList(names)
  return props.connection?.interfaceName || t('modemDetail.settings.internetNone')
})
const addressRows = computed(() =>
  (['ipv4', 'ipv6'] as const).map((family) => {
    const key = family === 'ipv4' ? 'ipv4Addresses' : 'ipv6Addresses'
    const policy = dualStatus.value?.[family]
    const conflict =
      policy === 'defaultConflict' || policy === 'routeConflict' || policy === 'hashConflict'
    return {
      label: t(
        family === 'ipv4'
          ? 'modemDetail.settings.internetIPv4'
          : 'modemDetail.settings.internetIPv6',
      ),
      addresses: formatList(
        onlinePaths.value?.flatMap((path) => path[key]) ?? props.connection?.[key],
      ),
      hint: conflict ? t(`modemDetail.settings.dualDial.${policy}`) : '',
    }
  }),
)
const dnsLabel = computed(() => formatList(props.connection?.dns))
const customDNSServers = computed(() => splitCustomDNS(customDns.value))
const customDNSChanged = computed(
  () => customDNSServers.value.join(',') !== props.connection?.customDNS?.join(','),
)
const durationLabel = computed(() => formatDuration(props.connection?.durationSeconds ?? 0))
const txLabel = computed(() => formatByteSize(props.connection?.txBytes ?? 0))
const rxLabel = computed(() => formatByteSize(props.connection?.rxBytes ?? 0))
const bandwidthLabel = computed(() => {
  const tx = props.connection?.txBytes ?? 0
  const rx = props.connection?.rxBytes ?? 0
  return formatByteSize(tx + rx)
})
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
              <CheckCircle2
                v-if="props.isConnected"
                class="size-3"
              />
              <CircleX
                v-else
                class="size-3"
              />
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
            <p class="mt-1 font-semibold break-all text-foreground">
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
            <p
              class="mt-1 truncate font-semibold text-foreground"
              :title="bandwidthLabel"
            >
              {{ bandwidthLabel }}
            </p>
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
        <div
          v-if="connection?.dualDialSupported || dualDial || connection?.dualDial"
          class="flex items-center justify-between gap-3"
        >
          <div class="min-w-0 flex-1 space-y-1">
            <Label for="dual-dial">{{ t('modemDetail.settings.dualDial.title') }}</Label>
            <p
              id="dual-dial-hint"
              class="text-xs leading-5 text-muted-foreground"
            >
              {{ t('modemDetail.settings.dualDial.hint') }}
            </p>
          </div>
          <Switch
            id="dual-dial"
            v-model="dualDial"
            :disabled="isConnectionInputDisabled"
            aria-describedby="dual-dial-hint"
          />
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
        <CardTitle class="text-base">{{ t('modemDetail.settings.internetAPNLabel') }}</CardTitle>
      </CardHeader>
      <CardContent class="px-4">
        <Tabs
          v-if="dualDial && secondaryProfile"
          :default-value="initialAPNTab"
          class="gap-4"
        >
          <TabsList :aria-label="t('modemDetail.settings.internetAPNLabel')">
            <TabsTrigger value="primary">
              {{ t('modemDetail.settings.dualDial.primary') }}
            </TabsTrigger>
            <TabsTrigger value="secondary">
              {{ t('modemDetail.settings.dualDial.secondary') }}
            </TabsTrigger>
          </TabsList>
          <TabsContent value="primary">
            <InternetAPNFields
              v-model:apn="apn"
              v-model:profile="primaryProfile"
              id-prefix="modem-internet"
              :placeholder="t('modemDetail.settings.internetAPNPlaceholder')"
              :disabled="isConnectionInputDisabled"
            />
          </TabsContent>
          <TabsContent value="secondary">
            <InternetAPNFields
              v-model:apn="secondaryApn"
              v-model:profile="secondaryProfile"
              id-prefix="modem-internet-secondary"
              :placeholder="t('modemDetail.settings.dualDial.required')"
              :disabled="isConnectionInputDisabled"
              required
            />
          </TabsContent>
        </Tabs>
        <InternetAPNFields
          v-else
          v-model:apn="apn"
          v-model:profile="primaryProfile"
          id-prefix="modem-internet"
          :placeholder="t('modemDetail.settings.internetAPNPlaceholder')"
          :disabled="isConnectionInputDisabled"
        />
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
          <div
            v-for="row in addressRows"
            :key="row.label"
          >
            <div class="flex items-start justify-between gap-4">
              <span class="text-muted-foreground">{{ row.label }}</span>
              <span class="text-right font-medium break-all text-foreground">{{
                row.addresses
              }}</span>
            </div>
            <p
              v-if="row.hint"
              class="mt-1 text-right text-xs text-muted-foreground"
            >
              {{ row.hint }}
            </p>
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
