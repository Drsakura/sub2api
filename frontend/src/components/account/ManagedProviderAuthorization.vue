<template>
  <section class="space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-600">
    <h3 class="font-medium text-gray-900 dark:text-white">{{ managedProviders[provider] }} · OAuth</h3>
    <p class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.accounts.managed.hint') }}</p>
    <p v-if="provider === 'workbuddy'" class="rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-300">
      {{ t('admin.accounts.managed.workbuddyNotice') }}
    </p>
    <div aria-live="polite" class="text-sm">
      <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
      <p v-else-if="state === 'ready'" class="break-words font-medium text-green-700 dark:text-green-400">
        {{ t('admin.accounts.managed.ready') }} <span v-if="accountLabel">· {{ accountLabel }}</span>
      </p>
      <p v-else-if="state === 'pending'" class="text-gray-600 dark:text-gray-300">
        {{ t('admin.accounts.managed.pending') }}
        <a :href="href" target="_blank" rel="noopener noreferrer" class="font-medium text-primary-600 underline dark:text-primary-400">
          {{ t('admin.accounts.managed.open') }}
        </a>
      </p>
    </div>
    <button
      type="button"
      data-testid="managed-auth-start"
      :class="['btn', state === 'idle' ? 'btn-primary' : 'btn-secondary']"
      :disabled="state === 'starting' || disabled"
      @click="start"
    >
      {{ state === 'starting' ? t('common.loading') : state === 'idle' ? t('admin.accounts.managed.start') : t('admin.accounts.managed.restart') }}
    </button>
  </section>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { managedProviderAPI } from '@/api/admin/managedProviders'
import { managedProviders, type ManagedProvider } from '@/constants/managedProviders'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{ provider: ManagedProvider; disabled: boolean }>()
const emit = defineEmits<{ 'update:flow': [id: string] }>()
const { t } = useI18n()
const state = ref<'idle' | 'starting' | 'pending' | 'ready'>('idle')
const accountLabel = ref('')
const error = ref('')
const href = ref('')
let controller: AbortController | undefined
let pollTimer: number | undefined
let expiration: number | undefined

function stop() {
  controller?.abort()
  window.clearTimeout(pollTimer)
  window.clearTimeout(expiration)
  href.value = ''
}

function reset(message = '') {
  stop()
  state.value = 'idle'
  error.value = message
  accountLabel.value = ''
  emit('update:flow', '')
}

async function start() {
  reset()
  state.value = 'starting'
  controller = new AbortController()
  const { signal } = controller
  // Open synchronously so popup blockers don't require another click. Never retain
  // a handle to the provider page; the server alone observes the OAuth callback.
  let tab: Window | null = null
  const failed = t('admin.accounts.managed.failed')
  try {
    tab = window.open('about:blank', '_blank')
    if (tab) tab.opener = null
    const auth = await managedProviderAPI.start(props.provider, signal)
    if (signal.aborted) { tab?.close(); return }
    let url: URL
    try { url = new URL(auth.authorization_url) } catch { throw new Error(failed) }
    if (url.protocol !== 'https:' || url.username || url.password || !/^[A-Za-z0-9_-]{43}$/.test(auth.flow_id) ||
        !Number.isSafeInteger(auth.expires_in) || auth.expires_in <= 0) {
      throw new Error(failed)
    }
    href.value = url.href
    state.value = 'pending'
    if (tab && !tab.closed) tab.location.replace(url.href)
    tab = null
    expiration = window.setTimeout(() => reset(t('admin.accounts.managed.expired')), auth.expires_in * 1000)
    const poll = async () => {
      try {
        const result = await managedProviderAPI.status(props.provider, auth.flow_id, signal)
        if (signal.aborted) return
        if (result.status === 'pending') {
          pollTimer = window.setTimeout(poll, 2500)
        } else if (result.status === 'ready') {
          if (result.expires_in && result.expires_in > 0) {
            window.clearTimeout(expiration)
            expiration = window.setTimeout(() => reset(t('admin.accounts.managed.expired')), result.expires_in * 1000)
          }
          state.value = 'ready'
          href.value = ''
          accountLabel.value = result.account_label || ''
          emit('update:flow', auth.flow_id)
        } else reset(failed)
      } catch (err) {
        if (!signal.aborted) reset(extractApiErrorMessage(err, failed))
      }
    }
    pollTimer = window.setTimeout(poll, 2500)
  } catch (err) {
    tab?.close()
    if (!signal.aborted) reset(extractApiErrorMessage(err, failed))
  }
}

onBeforeUnmount(stop)
</script>
