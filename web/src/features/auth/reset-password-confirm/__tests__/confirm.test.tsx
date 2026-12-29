/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

import { ResetPasswordConfirm } from '..'

const { post, navigate, copy } = vi.hoisted(() => ({
  post: vi.fn(),
  navigate: vi.fn(),
  copy: vi.fn(),
}))

vi.mock('@/lib/api', () => ({ api: { post } }))
vi.mock('@/lib/copy-to-clipboard', () => ({ copyToClipboard: copy }))
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => navigate }))
vi.mock('../../auth-layout', () => ({
  AuthLayout: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}))

function renderConfirm() {
  render(
    <ResetPasswordConfirm email='fixture+mail@example.com' token='local-link' />
  )
  return screen.getByRole('button', {
    name: 'auth.resetPasswordConfirm.confirm',
  })
}

describe('Password reset confirmation', () => {
  it('shows business errors returned with status 200 and provides recovery', async () => {
    const user = userEvent.setup()
    post.mockResolvedValueOnce({
      data: { success: false, message: 'This link has expired' },
    })
    await user.click(renderConfirm())
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'This link has expired'
    )
    expect(copy).not.toHaveBeenCalled()
    await user.click(
      screen.getByRole('button', { name: 'Request a new reset link' })
    )
    expect(navigate).toHaveBeenCalledWith({
      to: '/forgot-password',
      replace: true,
    })
  })

  it('never silently fails on a transport or malformed response', async () => {
    const user = userEvent.setup()
    post.mockRejectedValueOnce(new Error('offline'))
    await user.click(renderConfirm())
    expect(await screen.findByRole('alert')).toHaveTextContent('Request failed')
    expect(
      screen.getByRole('button', { name: 'Request a new reset link' })
    ).toBeEnabled()
  })

  it('submits only once and leaves a selectable password if copy fails', async () => {
    const user = userEvent.setup()
    let done: (data: unknown) => void = () => {}
    post.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          done = resolve
        })
    )
    copy.mockResolvedValueOnce(false)
    const button = renderConfirm()
    await user.dblClick(button)
    expect(post).toHaveBeenCalledTimes(1)
    expect(button).toBeDisabled()
    done({ data: { success: true, data: 'local-password' } })
    const password = await screen.findByLabelText('New password')
    expect(password).toHaveValue('local-password')
    expect(password).toHaveAttribute('readonly')
    expect(password).toBeEnabled()
    expect(
      screen.queryByText('Password has been copied to clipboard')
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', {
        name: 'auth.resetPasswordConfirm.backToLogin',
      })
    ).toBeEnabled()
  })

  it('handles missing query values without issuing a request', () => {
    render(<ResetPasswordConfirm />)
    expect(screen.getByRole('alert')).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Request a new reset link' })
    ).toBeVisible()
    expect(post).not.toHaveBeenCalled()
  })
})
