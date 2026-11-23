import { beforeEach, describe, expect, it, vi } from 'vitest'
import { authStore, getRouter, resetRouterHarness, runGuard } from './routerHarness'

// pelican-access.spec.ts checks the IQ-test showcase routes. The user page and its gallery alias
// read the showcase switch for the signed-in account, while the administrator plan page keeps
// its ordinary administrator access.

const readVisibility = vi.hoisted(() => vi.fn())
vi.mock('@/composables/usePelicanVisibility', () => ({ readPelicanVisibility: readVisibility }))

describe('Pelican test routes', () => {
  beforeEach(async () => {
    readVisibility.mockReset()
    await resetRouterHarness()
    authStore.isAuthenticated = true
    authStore.isAdmin = false
    Object.assign(authStore, { user: { id: 9 } })
  })

  // The user page requires sign-in, while plan management also requires an administrator.
  it('requires sign-in for the showcase and an administrator for plan management', () => {
    const router = getRouter()
    expect(router.resolve('/pelican-tests').meta).toMatchObject({
      requiresAuth: true,
      requiresAdmin: false,
      requiresPelicanShowcase: true,
    })
    expect(router.resolve('/admin/pelican-tests').meta).toMatchObject({
      requiresAuth: true,
      requiresAdmin: true,
    })
  })

  // A disabled showcase sends both direct links to the dashboard, and administrators can still
  // open the plan page to change the switch.
  it('redirects both showcase links while the showcase is disabled', async () => {
    readVisibility.mockResolvedValue({ enabled: false, api_enabled: true })
    for (const path of ['/pelican-tests', '/pelican-showcase']) {
      const blocked = runGuard(path)
      await blocked.navigation
      expect(blocked.next).toHaveBeenCalledWith('/dashboard')
    }

    authStore.isAdmin = true
    const admin = runGuard('/admin/pelican-tests')
    await admin.navigation
    expect(admin.next).toHaveBeenCalledWith()

    readVisibility.mockResolvedValue({ enabled: true, api_enabled: false })
    const open = runGuard('/pelican-tests')
    await open.navigation
    expect(open.next).toHaveBeenCalledWith()
  })
})
