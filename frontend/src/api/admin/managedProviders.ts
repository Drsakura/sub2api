import { apiClient } from '../client'
import type { ManagedProvider } from '@/constants/managedProviders'
import type { Account, CreateAccountRequest } from '@/types'

interface Authorization {
  flow_id: string
  authorization_url: string
  expires_in: number
}

interface AuthorizationStatus {
  status: 'pending' | 'ready' | 'failed'
  account_label?: string
  expires_in?: number
}

export const managedProviderAPI = {
  async start(provider: ManagedProvider, signal: AbortSignal) {
    const { data } = await apiClient.post<Authorization>(`/admin/managed-providers/${provider}/start`, {}, { signal })
    return data
  },
  async status(provider: ManagedProvider, flowId: string, signal: AbortSignal) {
    const { data } = await apiClient.get<AuthorizationStatus>(
      `/admin/managed-providers/${provider}/status/${encodeURIComponent(flowId)}`, { signal }
    )
    return data
  },
  async complete(provider: ManagedProvider, flowId: string, account: Omit<CreateAccountRequest, 'credentials'>) {
    const { data } = await apiClient.post<Account>(`/admin/managed-providers/${provider}/complete`, {
      flow_id: flowId, account
    }, { headers: { 'Idempotency-Key': `managed-${provider}-${flowId}` } })
    return data
  },
}
