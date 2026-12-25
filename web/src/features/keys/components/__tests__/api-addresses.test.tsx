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
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { useStatus } from '@/hooks/use-status'

import { ApiAddresses } from '../api-addresses'

vi.mock('@/hooks/use-status', () => ({ useStatus: vi.fn() }))

const primary = 'https://api.example.org/v1'
const alternate = 'https://backup.example.org/proxy/v1'

function setStatus(enabled: boolean, urls: string[]) {
  vi.mocked(useStatus).mockReturnValue({
    status: {
      model_api_address: primary,
      api_info_enabled: enabled,
      api_info: urls.map((url, i) => ({
        url,
        route: `Route ${i}`,
        description: `Info ${i}`,
        color: 'blue',
      })),
    },
    loading: false,
    error: null,
  })
}

it('displays and copies the default even when the API info panel is disabled', async () => {
  const user = userEvent.setup()
  setStatus(false, [alternate])
  const { rerender } = render(<ApiAddresses />)
  expect(screen.getByText(primary)).toBeVisible()
  expect(
    screen.queryByRole('button', { name: /Other addresses/ })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: `Copy URL ${primary}` }))
  expect(await navigator.clipboard.readText()).toBe(primary)
  setStatus(true, [`${primary}/`, 'javascript:alert(1)'])
  rerender(<ApiAddresses />)
  expect(
    screen.queryByRole('button', { name: /Other addresses/ })
  ).not.toBeInTheDocument()
})

it('keeps the URL in the toolbar and copies it without opening a popup', async () => {
  const user = userEvent.setup()
  setStatus(true, [alternate])
  render(<ApiAddresses />)
  const trigger = screen.getByRole('button', { name: /Other addresses/ })
  expect(trigger).toHaveTextContent(primary)
  expect(trigger).toHaveAttribute('aria-haspopup', 'dialog')
  await user.click(screen.getByRole('button', { name: `Copy URL ${primary}` }))
  expect(await navigator.clipboard.readText()).toBe(primary)
  expect(trigger).toHaveAttribute('aria-expanded', 'false')
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

it('opens only alternatives by keyboard, copies independently and restores focus on Escape', async () => {
  const user = userEvent.setup()
  setStatus(true, [primary, alternate, `${alternate}/`])
  render(<ApiAddresses />)
  const trigger = screen.getByRole('button', { name: /Other addresses/ })
  expect(screen.queryByText(alternate)).not.toBeInTheDocument()
  trigger.focus()
  await user.keyboard('{Enter}')
  const menu = within(
    await screen.findByRole('dialog', { name: 'Other addresses' })
  )
  expect(menu.queryByText(primary)).not.toBeInTheDocument()
  expect(menu.getByText(alternate)).toBeVisible()
  expect(menu.getByText('Route 1')).toBeVisible()
  expect(menu.getByText('Info 1')).toBeVisible()
  await user.click(menu.getByRole('button', { name: `Copy URL ${alternate}` }))
  expect(await navigator.clipboard.readText()).toBe(alternate)
  expect(trigger).toHaveAttribute('aria-expanded', 'true')
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  expect(trigger).toHaveFocus()
  expect(screen.getByText(primary)).toBeVisible()
})
