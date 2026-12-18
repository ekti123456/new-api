import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { type User, userSchema } from '../../types'
import { CYBReviewCell } from '../cyb-review-cell'

const ordinary = {
  id: 31,
  username: 'new-account',
  display_name: '',
  role: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
  status: 1,
  first_cyb_at: 0,
  cyb_request_filter: false,
  cyb_codex_review: false,
}

function renderRow(changes: Partial<User> = {}) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <CYBReviewCell user={userSchema.parse({ ...ordinary, ...changes })} />
    </QueryClientProvider>
  )
}

describe('CYB review controls', () => {
  beforeEach(() => {
    useAuthStore.getState().auth.setUser({ id: 1, username: 'root', role: 100 })
  })
  afterEach(() => {
    useAuthStore.getState().auth.reset()
  })

  it('shows both off switches before the first incident and saves only the selected control', async () => {
    const user = userEvent.setup()
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    renderRow()
    const filter = screen.getByRole('switch', { name: 'NewAPI request filter' })
    expect(filter).not.toBeChecked()
    expect(
      screen.getByRole('switch', { name: 'Codex2 enhanced review' })
    ).not.toBeChecked()
    expect(screen.queryByText(/First CYB/)).not.toBeInTheDocument()
    await user.tab()
    expect(filter).toHaveFocus()
    await user.keyboard(' ')
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith('/api/user/31/cyb-review', {
        field: 'cyb_request_filter',
        enabled: true,
      })
    )
  })

  it('keeps a real incident visible and protects privileged accounts', () => {
    renderRow({ first_cyb_at: 1710000000, role: 10 })
    expect(screen.getByText(/First CYB/)).toBeVisible()
    expect(screen.getAllByRole('switch')).toHaveLength(2)
    for (const control of screen.getAllByRole('switch')) {
      expect(control).toHaveAttribute('aria-disabled', 'true')
    }
  })

  it('reports the remaining days and resets just the manual exception', async () => {
    const user = userEvent.setup()
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    renderRow({
      new_user_review_days_left: 5,
      cyb_request_filter_manual: true,
      cyb_codex_review: true,
    })
    expect(screen.getByText('New user · 5d left')).toBeVisible()
    expect(
      screen.getByRole('switch', { name: 'NewAPI request filter' })
    ).not.toBeChecked()
    expect(
      screen.getByRole('switch', { name: 'Codex2 enhanced review' })
    ).toBeChecked()
    expect(screen.getAllByRole('button')).toHaveLength(1)
    await user.click(
      screen.getByRole('button', {
        name: 'Restore automatic setting for NewAPI request filter',
      })
    )
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith('/api/user/31/cyb-review', {
        field: 'cyb_request_filter',
        reset: true,
      })
    )
  })

  it.each([
    { viewer: 10, deleted: null },
    { viewer: 100, deleted: '2026-04-28T08:01:00Z' },
  ])(
    'disallows writes by non-root or to a deleted target ($viewer, $deleted)',
    async (tc) => {
      const user = userEvent.setup()
      const put = vi
        .spyOn(api, 'put')
        .mockResolvedValue({ data: { success: true } })
      useAuthStore
        .getState()
        .auth.setUser({ id: 2, username: 'viewer', role: tc.viewer })
      renderRow({ DeletedAt: tc.deleted, cyb_request_filter_manual: true })
      expect(screen.queryByRole('button')).not.toBeInTheDocument()
      for (const control of screen.getAllByRole('switch')) {
        expect(control).toHaveAttribute('aria-disabled', 'true')
        await user.click(control)
      }
      expect(put).not.toHaveBeenCalled()
    }
  )

  it('keeps the saved state and permits another attempt after a failed update', async () => {
    const user = userEvent.setup()
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: false, message: 'Denied' } })
    renderRow({
      cyb_request_filter: true,
      cyb_codex_review: true,
      new_user_review_days_left: 1,
    })
    const review = screen.getByRole('switch', {
      name: 'Codex2 enhanced review',
    })
    await user.click(review)
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith('/api/user/31/cyb-review', {
        field: 'cyb_codex_review',
        enabled: false,
      })
    )
    await waitFor(() =>
      expect(review).not.toHaveAttribute('aria-disabled', 'true')
    )
    expect(review).toBeChecked()
  })
})
