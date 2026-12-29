import { describe, expect, it, vi } from 'vitest'
import { managedProviderAPI } from '@/api/admin/managedProviders'

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get, post } }))

describe('managed provider admin API', () => {
  it.each(['accio', 'workbuddy'] as const)('keeps the %s exchange on the admin server and retries completion with a stable key', async provider => {
    const base = `/admin/managed-providers/${provider}`
    const signal = new AbortController().signal
    const flow = 'f'.repeat(43)
    const account = { name: 'Team', platform: 'openai', type: 'apikey' } as const
    post.mockResolvedValueOnce({ data: { flow_id: flow } })
    get.mockResolvedValueOnce({ data: { status: 'ready' } })
    expect(await managedProviderAPI.start(provider, signal)).toEqual({ flow_id: flow })
    expect(post).toHaveBeenLastCalledWith(`${base}/start`, {}, { signal })
    expect(await managedProviderAPI.status(provider, flow, signal)).toEqual({ status: 'ready' })
    expect(get).toHaveBeenLastCalledWith(`${base}/status/${flow}`, { signal })
    post.mockRejectedValueOnce(new Error('timeout')).mockResolvedValueOnce({ data: { id: 8 } })
    await expect(managedProviderAPI.complete(provider, flow, account)).rejects.toThrow('timeout')
    expect(await managedProviderAPI.complete(provider, flow, account)).toEqual({ id: 8 })
    expect(post).toHaveBeenLastCalledWith(`${base}/complete`, { flow_id: flow, account }, {
      headers: { 'Idempotency-Key': `managed-${provider}-${flow}` }
    })
    expect(post.mock.calls.at(-2)).toEqual(post.mock.calls.at(-1))
  })
})
