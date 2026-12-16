<script setup lang="ts">
import { Button } from '@/components/ui/button'
import { useI18n } from 'vue-i18n'
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { confirmingLeave, resolveNavigation } from '@/composables/useNavigationGuard'

const { t } = useI18n()
</script>

<template>
  <AlertDialog
    :open="confirmingLeave"
    @update:open="(open) => !open && resolveNavigation(false)"
  >
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>{{ t('draft.title') }}</AlertDialogTitle>
        <AlertDialogDescription>{{ t('draft.message') }}</AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel @click="resolveNavigation(false)">{{
          t('draft.stay')
        }}</AlertDialogCancel>
        <Button
          type="button"
          variant="destructive"
          @click="resolveNavigation(true)"
          >{{ t('draft.discard') }}</Button
        >
      </AlertDialogFooter>
    </AlertDialogContent>
  </AlertDialog>
</template>
