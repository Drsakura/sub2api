export const managedProviders = {
  accio: 'Accio Team',
  workbuddy: 'WorkBuddy',
} as const

export type ManagedProvider = keyof typeof managedProviders

export function managedProviderLabel(value: unknown): string {
  return value === 'accio' || value === 'workbuddy' ? managedProviders[value] : ''
}
