<script setup lang="ts">
import { ref } from 'vue'
import { Pencil, Plus, Trash2 } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'

import SettingsNotificationEditor from '@/components/settings/SettingsNotificationEditor.vue'
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader } from '@/components/ui/card'
import { Switch } from '@/components/ui/switch'
import { useSettingsContext } from '@/composables/useSettingsContext'
import type { SettingsChannelInput, SettingsChannelOption } from '@/types/settings'

const { t, te } = useI18n()
const {
  channels,
  channelOptions,
  channelSchemas,
  createChannel,
  deleteChannel,
  isSaving,
  isSavingChannel,
  setChannelEnabled,
  updateChannel,
} = useSettingsContext()

const editor = ref<{ id?: string } | null>(null)
const deleteTarget = ref<SettingsChannelOption | null>(null)

const save = async (type: string, payload: SettingsChannelInput) => {
  if (!editor.value) return
  const id = editor.value.id
  const saved = id ? await updateChannel(id, payload) : await createChannel({ type, ...payload })
  if (saved) editor.value = null
}

const closeDelete = (open: boolean) => {
  if (!open && !isSavingChannel.value) deleteTarget.value = null
}

const confirmDelete = async () => {
  const id = deleteTarget.value?.id
  if (id && (await deleteChannel(id))) deleteTarget.value = null
}
</script>

<template>
  <Card class="gap-0 border-0 py-0 shadow-sm">
    <CardHeader class="flex flex-row flex-wrap items-center justify-between gap-3 p-4">
      <h2 class="text-sm font-semibold">{{ t('settings.notificationRouting') }}</h2>
      <Button
        id="settings-add-channel"
        type="button"
        size="sm"
        :disabled="isSaving || channelSchemas.length === 0"
        @click="editor = {}"
      >
        <Plus class="size-4" />
        {{ t('settings.addChannel') }}
      </Button>
    </CardHeader>
    <CardContent class="px-4">
      <p
        v-if="channelOptions.length === 0"
        class="border-t py-4 text-sm text-muted-foreground"
      >
        {{ t('settings.channelsEmpty') }}
      </p>
      <div
        v-for="channel in channelOptions"
        :key="channel.id"
        :data-channel="channel.id"
        class="flex items-center justify-between gap-3 border-t py-3"
      >
        <div class="min-w-0">
          <div class="break-words text-sm font-medium">{{ channel.name }}</div>
          <div class="text-xs text-muted-foreground">
            {{ te(channel.typeLabel) ? t(channel.typeLabel) : channel.typeLabel }}
          </div>
        </div>
        <div class="flex shrink-0 items-center gap-2">
          <Switch
            :aria-label="t('settings.channelEnableAction', { name: channel.name })"
            :model-value="channel.enabled"
            :disabled="isSaving"
            @update:model-value="setChannelEnabled(channel.id, $event === true)"
          />
          <Button
            type="button"
            size="icon-sm"
            variant="ghost"
            :aria-label="t('settings.editChannel')"
            :disabled="isSaving"
            @click="editor = { id: channel.id }"
          >
            <Pencil class="size-4" />
          </Button>
          <Button
            type="button"
            size="icon-sm"
            variant="ghost"
            :aria-label="t('settings.deleteChannel')"
            :disabled="isSaving"
            @click="deleteTarget = channel"
          >
            <Trash2 class="size-4" />
          </Button>
        </div>
      </div>
    </CardContent>
  </Card>

  <SettingsNotificationEditor
    v-if="editor"
    :channel="editor.id ? channels[editor.id] : undefined"
    :channels="channels"
    :schemas="channelSchemas"
    :saving="isSavingChannel"
    @close="editor = null"
    @save="save"
  />

  <AlertDialog
    :open="deleteTarget !== null"
    @update:open="closeDelete"
  >
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>{{ t('settings.deleteChannel') }}</AlertDialogTitle>
        <AlertDialogDescription>
          {{ t('settings.deleteChannelDescription', { name: deleteTarget?.name }) }}
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel :disabled="isSavingChannel">{{
          t('settings.cancel')
        }}</AlertDialogCancel>
        <Button
          id="settings-confirm-delete-channel"
          type="button"
          variant="destructive"
          :disabled="isSaving"
          @click="confirmDelete"
        >
          {{ t('settings.deleteChannel') }}
        </Button>
      </AlertDialogFooter>
    </AlertDialogContent>
  </AlertDialog>
</template>
