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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { getRelayTraffic } from '../../../api'
import type { RelayTrafficData, RelayTrafficQuery } from '../../../types'
import { RelayTrafficPanel } from '../relay-traffic-panel'

vi.mock('../../../api', () => ({ getRelayTraffic: vi.fn() }))

function fixture(q: RelayTrafficQuery): RelayTrafficData {
  const totals = {
    requests: 9,
    failures: 1,
    ws_requests: 3,
    client_in: 5000,
    upstream_out: 1600,
    upstream_in: 600,
    client_out: 400,
    image_bytes: 4200,
    compression_saved: 800,
    upload_saved: 2000,
    forward_saved: 2600,
    reused: 6,
    misses: 2,
  }
  return {
    since: 1710000000,
    until: 1710085000,
    totals,
    has_more: q.page === 1 && q.group === 'user',
    items: [
      {
        ...totals,
        username: q.page === 1 ? 'Alice' : 'Bob',
        user_id: 42,
        session_tag: q.group === 'session' ? 'aabbcc445566778899001122' : '',
      },
    ],
  }
}
function mount() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  return render(
    <QueryClientProvider client={client}>
      <RelayTrafficPanel username='team' />
    </QueryClientProvider>
  )
}
describe('Relay traffic panel', () => {
  beforeEach(() => {
    vi.mocked(getRelayTraffic).mockImplementation((q) =>
      Promise.resolve(fixture(q))
    )
  })
  it('totals actual bytes only and drills down from a keyboard-accessible user', async () => {
    const user = userEvent.setup()
    mount()
    const alice = await screen.findByRole('button', { name: 'Alice' })
    expect(getRelayTraffic).toHaveBeenCalledWith(
      expect.objectContaining({
        group: 'user',
        page: 1,
        hours: 24,
        username: 'team',
      })
    )
    expect(screen.getByText('5.6 KB')).toBeVisible()
    expect(screen.getByText('2 KB')).toBeVisible()
    expect(screen.getByText('4.6 KB')).toBeVisible()
    expect(within(screen.getByRole('table')).getByText('7.6 KB')).toBeVisible()
    alice.focus()
    await user.keyboard('{Enter}')
    expect(await screen.findByText('aabbcc445566')).toBeVisible()
    expect(getRelayTraffic).toHaveBeenLastCalledWith(
      expect.objectContaining({ group: 'session', user_id: 42, page: 1 })
    )
    await user.click(screen.getByRole('button', { name: 'Image savings' }))
    const table = within(screen.getByRole('table'))
    expect(table.getByText('2.6 KB')).toBeVisible()
    expect(table.getByText('2 KB')).toBeVisible()
    expect(table.getByText('800 B')).toBeVisible()
    expect(table.getByText('6')).toBeVisible()
    await user.click(screen.getByRole('button', { name: 'Back' }))
    expect(await screen.findByRole('button', { name: 'Alice' })).toBeVisible()
  })
  it('resets paging on time or grouping changes, and refreshes the same filter', async () => {
    const user = userEvent.setup()
    mount()
    await user.click(await screen.findByRole('button', { name: 'Next page' }))
    expect(await screen.findByRole('button', { name: 'Bob' })).toBeVisible()
    await user.click(screen.getByRole('button', { name: '7 days' }))
    await waitFor(() =>
      expect(getRelayTraffic).toHaveBeenLastCalledWith(
        expect.objectContaining({ page: 1, hours: 168 })
      )
    )
    await user.click(screen.getByRole('button', { name: 'By session' }))
    expect(await screen.findByText('aabbcc445566')).toBeVisible()
    const last = vi.mocked(getRelayTraffic).mock.calls.length
    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(getRelayTraffic).toHaveBeenCalledTimes(last + 1))
    expect(getRelayTraffic).toHaveBeenLastCalledWith(
      expect.objectContaining({
        group: 'session',
        user_id: undefined,
        hours: 168,
      })
    )
  })
  it('distinguishes an error from empty data', async () => {
    const user = userEvent.setup()
    vi.mocked(getRelayTraffic)
      .mockRejectedValueOnce(new Error('offline'))
      .mockImplementationOnce((q) =>
        Promise.resolve({ ...fixture(q), items: [], has_more: false })
      )
    mount()
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(await screen.findByText('No data')).toBeVisible()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
