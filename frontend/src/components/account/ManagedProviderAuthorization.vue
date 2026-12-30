<template>
  <section class="space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-600">
    <h3 class="font-medium text-gray-900 dark:text-white">{{ managedProviders[provider] }} · OAuth</h3>
    <p v-if="checking" class="text-sm text-gray-600 dark:text-gray-300">{{ t('common.loading') }}</p>
    <div v-else-if="issues.length" role="alert" class="space-y-2 break-words text-sm text-amber-800 dark:text-amber-200">
      <p>{{ t(provider === 'accio' ? 'admin.accounts.managed.accioSetup' : 'admin.accounts.managed.workbuddySetup') }}</p>
      <p>{{ t('admin.accounts.managed.checkSettings') }}</p>
      <ul class="list-inside list-disc break-all font-mono text-xs">
        <li v-for="key in issues" :key="key">{{ key }}</li>
      </ul>
      <a href="https://github.com/Drsakura/sub2api/blob/main/docs/managed-providers.md" target="_blank" rel="noopener noreferrer" class="underline">
        {{ t('admin.accounts.managed.setupGuide') }}
      </a>
    </div>
    <fieldset v-else-if="setup" class="space-y-3 text-sm" :disabled="state === 'starting'">
      <legend class="font-medium">{{ t('admin.accounts.managed.firstSetup') }}</legend>
      <label class="block">{{ t('admin.accounts.managed.site') }}
        <select v-model="region" class="input mt-1">
          <option value="cn">{{ t('admin.accounts.managed.cn') }}</option>
          <option value="global">{{ t('admin.accounts.managed.global') }}</option>
        </select>
      </label>
      <template v-if="provider === 'accio'">
        <p v-if="serverClient" data-testid="accio-server-client" class="text-green-700 dark:text-green-400">{{ t('admin.accounts.managed.serverClient') }}</p>
        <label v-else class="block">{{ t('admin.accounts.managed.clientId') }}
          <input v-model.trim="clientId" class="input mt-1" autocomplete="off" data-testid="accio-client-id" />
        </label>
        <p class="text-gray-600 dark:text-gray-300">{{ t('admin.accounts.managed.callback') }}</p>
        <code class="block select-all break-all rounded bg-gray-100 p-2 text-xs dark:bg-dark-800">{{ callback }}</code>
      </template>
      <template v-else>
        <label class="block">{{ t('admin.accounts.managed.method') }}
          <select v-model="direct" class="input mt-1" @change="consent = false; panelKey = ''">
            <option :value="true">{{ t('admin.accounts.managed.direct') }}</option>
            <option :value="false">WorkBuddy2API</option>
          </select>
        </label>
        <label v-if="!direct" class="block">{{ t('admin.accounts.managed.panel') }}
          <input v-model.trim="panelURL" class="input mt-1" placeholder="http://wb2api:7863" autocomplete="off" />
        </label>
        <label v-if="!direct" class="block">{{ t('admin.accounts.managed.panelKey') }}
          <input v-model.trim="panelKey" class="input mt-1" type="password" autocomplete="new-password" />
        </label>
        <label class="flex items-center gap-2"><input v-model="consent" type="checkbox" />
          {{ t(direct ? 'admin.accounts.managed.directConsent' : 'admin.accounts.managed.consent') }}
        </label>
      </template>
      <p v-if="!secure" class="text-amber-700">{{ t('admin.accounts.managed.https') }}</p>
    </fieldset>
    <p v-else-if="!checkFailed" class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.accounts.managed.hint') }}</p>
    <p v-if="provider === 'workbuddy'" class="rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-300">
      {{ t(direct ? 'admin.accounts.managed.directNotice' : 'admin.accounts.managed.workbuddyNotice') }}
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
    <div v-if="teams.length" class="space-y-2">
      <p class="text-sm">{{ t('admin.accounts.managed.selectTeam') }}</p>
      <button v-for="team in teams" :key="team" type="button" class="btn btn-secondary mr-2 break-all"
        :disabled="choosing" @click="selectTeam(team)">{{ team }}</button>
    </div>
    <details v-if="models.length" class="text-sm">
      <summary class="cursor-pointer">{{ t('admin.accounts.managed.models') }} ({{ models.length }})</summary>
      <div class="mt-2 max-h-40 overflow-y-auto break-all"><div v-for="model in models" :key="model">{{ model }}</div></div>
    </details>
    <button v-if="checkFailed || issues.length" type="button" class="btn btn-secondary" @click="checkConfiguration">
      {{ t('admin.accounts.managed.recheck') }}
    </button>
    <button
      v-else-if="!checking"
      type="button"
      data-testid="managed-auth-start"
      :class="['btn', state === 'idle' ? 'btn-primary' : 'btn-secondary']"
      :disabled="state === 'starting' || disabled || choosing || (setup && !canConfigure)"
      @click="start"
    >
      {{ state === 'starting' ? t('common.loading') : state === 'idle' ? t('admin.accounts.managed.start') : t('admin.accounts.managed.restart') }}
    </button>
    <button v-if="editable && !setup && state !== 'starting'" type="button" class="btn btn-secondary ml-2" @click="reset(); setup = true">
      {{ t('admin.accounts.managed.editSetup') }}
    </button>
    <TotpStepUpDialog v-if="setup" :controller="stepUp" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useStepUp } from '@/composables/useStepUp'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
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

const stepUp = useStepUp()
const setup = ref(false)
const editable = ref(false)
const secure = window.location.protocol === 'https:'
const callback = window.location.origin + '/api/v1/managed-providers/accio/callback'
const clientId = ref('')
const serverClient = ref(false)
const direct = ref(false)
const panelURL = ref('')
const panelKey = ref('')
const consent = ref(false)
const region = ref('cn')
const canConfigure = computed(() => props.provider === 'accio'
  ? secure && (serverClient.value || !!clientId.value)
  : (direct.value || (!!panelURL.value && panelKey.value.length >= 16)) && consent.value && secure)
const teams = ref<string[]>([])
const models = ref<string[]>([])
const choosing = ref(false)
let selectTeam: (id: string) => Promise<void>
const checking = ref(true)
const checkFailed = ref(false)
const issues = ref<string[]>([])

async function checkConfiguration() {
  checking.value = true
  checkFailed.value = false
  issues.value = []
  error.value = ''
  controller = new AbortController()
  const { signal } = controller
  try {
    const result = await managedProviderAPI.configuration(props.provider, signal)
    if (!signal.aborted) {
      issues.value = result.issues
      setup.value = !!result.setup
      serverClient.value = !!result.client_id_configured
      if (props.provider === 'accio') region.value = result.region || 'cn'
      direct.value = setup.value || !!result.direct
      editable.value = !!result.editable
    }
  } catch (err) {
    if (signal.aborted) return
    checkFailed.value = true
    error.value = extractApiErrorMessage(err, t('admin.accounts.managed.failed'))
  } finally {
    if (!signal.aborted) checking.value = false
  }
}

onMounted(checkConfiguration)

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
  teams.value = []
  models.value = []
  choosing.value = false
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
    if (setup.value) {
      const settings = props.provider === 'accio'
        ? { region: region.value, ...(!serverClient.value && { client_id: clientId.value }), callback }
        : direct.value
          ? { region: region.value, direct: true, consent: consent.value }
          : { region: region.value, panel_url: panelURL.value, api_key: panelKey.value, consent: consent.value }
      await stepUp.run(() => managedProviderAPI.configure(props.provider, settings, signal))
      if (signal.aborted) { tab?.close(); return }
      panelKey.value = ''
      setup.value = false
      editable.value = true
    }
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
        } else if (result.status === 'select_team' && result.teams?.length) {
          state.value = 'idle'
          href.value = ''
          teams.value = result.teams
          selectTeam = async (team: string) => {
            if (signal.aborted || choosing.value) return
            choosing.value = true
            error.value = ''
            try {
              await managedProviderAPI.chooseTeam(auth.flow_id, team, signal)
              if (signal.aborted) return
              teams.value = []
              await poll()
            } catch (err) {
              if (!signal.aborted) error.value = extractApiErrorMessage(err, failed)
            } finally {
              if (!signal.aborted) choosing.value = false
            }
          }
        } else if (result.status === 'ready') {
          models.value = result.models || []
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
