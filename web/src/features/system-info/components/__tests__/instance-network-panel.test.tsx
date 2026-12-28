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
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, it, expect, vi } from 'vitest'

import { listInstanceNetworks, updateNetworkPolicy } from '../../api'
import type { InstanceNetwork } from '../../types'
import { InstanceNetworkPanel } from '../instance-network-panel'

vi.mock('../../api', () => ({
  listInstanceNetworks: vi.fn(),
  updateNetworkPolicy: vi.fn(),
}))
const example: InstanceNetwork = {
  node_name: 'edge-1',
  interfaces: 'eth0',
  direction: 'both',
  sampled_at_ms: 1710000000,
  rate_ready: true,
  stale: false,
  in_per_second: 2_500_000,
  out_per_second: 500_000,
  total_in: 80_000_000_000,
  total_out: 10_000_000_000,
  used_bytes: 82_000_000_000,
  cycle_start: 1710000000,
  cycle_in: 72_000_000_000,
  cycle_out: 10_000_000_000,
  next_reset: 1712200000,
  carry_bytes: 0,
  alert_percent: 80,
  reset_day: 1,
  limit_bytes: 100_000_000_000,
  alert_level: 1,
}
function mount() {
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <InstanceNetworkPanel />
    </QueryClientProvider>
  )
}

describe('Instance network', () => {
  beforeEach(() => {
    vi.mocked(listInstanceNetworks).mockResolvedValue([example])
    vi.mocked(updateNetworkPolicy).mockResolvedValue(example)
  })
  it('shows bits per second, total bytes and the current allowance separately', async () => {
    mount()
    expect(await screen.findByText('edge-1')).toBeVisible()
    expect(screen.getByText('20 Mbps')).toBeVisible()
    expect(screen.getByText('4 Mbps')).toBeVisible()
    expect(screen.getByText('90 GB')).toBeVisible()
    expect(screen.getByText('82 GB')).toBeVisible()
    expect(screen.getByRole('status')).toHaveTextContent('Usage warning')
    expect(screen.getByRole('progressbar')).toHaveAttribute(
      'aria-valuenow',
      '82'
    )
  })
  it('refreshes without losing a draft and submits settings for the selected node', async () => {
    const user = userEvent.setup()
    mount()
    await user.click(
      await screen.findByRole('button', { name: 'Usage alerts' })
    )
    const field = screen.getByRole('spinbutton', { name: 'Allowance (GB)' })
    await user.clear(field)
    await user.type(field, '2700')
    await user.click(screen.getByRole('button', { name: 'Upload only' }))
    await waitFor(
      () =>
        expect(
          vi.mocked(listInstanceNetworks).mock.calls.length
        ).toBeGreaterThanOrEqual(2),
      { timeout: 2200 }
    )
    expect(field).toHaveValue(2700)
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(updateNetworkPolicy).toHaveBeenCalled())
    expect(vi.mocked(updateNetworkPolicy).mock.calls[0][0]).toMatchObject({
      node_name: 'edge-1',
      limit_bytes: 2_700_000_000_000,
      alert_percent: 80,
      direction: 'outbound',
    })
  })
  it('does not report stale bandwidth as a live value', async () => {
    vi.mocked(listInstanceNetworks).mockResolvedValueOnce([
      { ...example, stale: true },
    ])
    mount()
    expect(await screen.findByText('Offline')).toBeVisible()
    expect(screen.queryByText('20 Mbps')).not.toBeInTheDocument()
    expect(screen.getByText('90 GB')).toBeVisible()
  })
})
