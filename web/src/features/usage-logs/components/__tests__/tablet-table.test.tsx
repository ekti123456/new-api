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
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { usageLogSchema } from '../../data/schema'
import { UsageLogsProvider, useLogsViewScope } from '../usage-logs-provider'
import { UsageLogsTable } from '../usage-logs-table'

const key = 'usage-logs:common:admin:column-visibility'
const logs = [1, 2].map((id) =>
  usageLogSchema.parse({
    id,
    user_id: id,
    username: `member-${id}`,
    created_at: 1760000000 + id,
    type: 2,
    model_name: 'gpt-5',
    prompt_tokens: 500 + id,
    quota: 42,
    use_time: 4,
    is_stream: id === 2,
    content: `sample-${id}`,
    request_id: `req-tablet-${id}`,
    other: JSON.stringify({
      stream_status:
        id === 2
          ? {
              status: 'error',
              end_reason: 'client_gone',
              delivery: { usage_source: 'missing' },
            }
          : undefined,
      admin_info: {
        request_classification: {
          type: 'user',
          ingress_type: 'user',
          related: false,
        },
      },
    }),
  })
)
beforeEach(() => {
  useAuthStore.getState().auth.setUser({ id: 1, role: 100, username: 'admin' })
  vi.spyOn(api, 'get').mockImplementation(async (url: string) => ({
    data: {
      success: true,
      data: url.includes('/stat')
        ? { quota: 0, rpm: 1, tpm: 3 }
        : { items: logs, total: 2 },
    },
    status: 200,
    statusText: 'OK',
    headers: {},
    config: { headers: {} },
  }))
})
afterEach(() => {
  useAuthStore.getState().auth.reset()
  vi.unstubAllGlobals()
  localStorage.clear()
})
function ScopeToggle() {
  const { setViewScope } = useLogsViewScope()
  return (
    <button type='button' onClick={() => setViewScope('self')}>
      Mine
    </button>
  )
}

function renderLogs() {
  const root = createRootRoute()
  const shell = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const route = createRoute({
    getParentRoute: () => shell,
    path: 'usage-logs/$section',
    component: () => (
      <UsageLogsProvider>
        <ScopeToggle />
        <UsageLogsTable logCategory='common' />
      </UsageLogsProvider>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([shell.addChildren([route])]),
    history: createMemoryHistory({ initialEntries: ['/usage-logs/common'] }),
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}
test('an admin can hide request type in View and the column stays hidden on remount', async () => {
  const user = userEvent.setup()
  const table = renderLogs()
  await screen.findByText('member-1')
  expect(screen.getAllByRole('cell', { name: '0%' })).toHaveLength(2)
  await user.click(screen.getByRole('button', { name: 'View' }))
  await user.click(
    await screen.findByRole('menuitemcheckbox', { name: 'Request type' })
  )
  await user.keyboard('{Escape}')
  expect(
    screen.queryByRole('columnheader', { name: 'Request type' })
  ).not.toBeInTheDocument()
  table.unmount()
  renderLogs()
  await screen.findByText('member-2')
  expect(
    screen.queryByRole('columnheader', { name: 'Request type' })
  ).not.toBeInTheDocument()
})
test('when Details is hidden, tapping a normal cell opens only that log', async () => {
  localStorage.setItem(key, JSON.stringify({ content: false }))
  const user = userEvent.setup()
  renderLogs()
  await screen.findByText('member-2')
  const row = screen.getByRole('row', { name: /member-2/ })
  expect(
    screen.queryByRole('columnheader', { name: 'Details' })
  ).not.toBeInTheDocument()
  await user.click(within(row).getAllByRole('cell')[0])
  expect(await screen.findByRole('dialog')).toHaveTextContent('req-tablet-2')
  expect(screen.getByRole('dialog')).not.toHaveTextContent('req-tablet-1')
})
test('when Details is hidden, the user control does not open log details', async () => {
  localStorage.setItem(key, JSON.stringify({ content: false }))
  const user = userEvent.setup()
  renderLogs()
  await user.click(await screen.findByText('member-1'))
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

function setViewport(width: number) {
  const original = window.matchMedia
  vi.stubGlobal('matchMedia', (query: string) => {
    const min = /min-width:\s*(\d+)px/.exec(query)
    const max = /max-width:\s*(\d+)px/.exec(query)
    const media = original(query)
    if (!min && !max) return media
    return {
      ...media,
      matches:
        (!min || width >= Number(min[1])) && (!max || width <= Number(max[1])),
    }
  })
}

test.each([1133, 820, 751])(
  'status remains accessible with stream column hidden at %i',
  async (width) => {
    setViewport(width)
    const user = userEvent.setup()
    renderLogs()
    await screen.findByText('member-2')
    const alerts = () =>
      screen.getAllByRole('button', { name: 'Downstream disconnected' })
    expect(alerts()).toHaveLength(1)
    expect(alerts()[0].closest('td')).toHaveAttribute(
      'data-column-id',
      'created_at'
    )
    await user.click(alerts()[0])
    expect(await screen.findByRole('dialog')).toHaveTextContent(
      'Missing usage receipt'
    )
    expect(screen.getByRole('dialog')).not.toHaveTextContent('req-tablet-2')
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'View' }))
    await user.click(
      await screen.findByRole('menuitemcheckbox', { name: 'Stream' })
    )
    await user.keyboard('{Escape}')
    expect(alerts()).toHaveLength(1)
    expect(alerts()[0].closest('td')).toHaveAttribute(
      'data-column-id',
      'is_stream'
    )
  }
)

test('the landscape tablet starts with eight columns and keeps the desktop preference intact', async () => {
  setViewport(1133)
  const desktop = JSON.stringify({
    channel: false,
    content: true,
    request_type: true,
  })
  localStorage.setItem(key, desktop)
  const user = userEvent.setup()
  const table = renderLogs()
  await screen.findByText('member-2')
  expect(
    screen.getAllByRole('columnheader').map((element) => element.textContent)
  ).toEqual([
    'Time',
    'Channel',
    'User',
    'Model',
    'Tokens',
    'Cache rate',
    'Cost',
    'Timing',
  ])
  expect(screen.getAllByRole('cell', { name: '0%' })).toHaveLength(2)
  await user.click(screen.getByRole('button', { name: 'View' }))
  await user.click(
    await screen.findByRole('menuitemcheckbox', { name: 'Request type' })
  )
  await user.keyboard('{Escape}')
  expect(
    screen.getByRole('columnheader', { name: 'Request type' })
  ).toBeInTheDocument()
  table.unmount()
  renderLogs()
  await screen.findByText('member-1')
  expect(
    screen.getByRole('columnheader', { name: 'Request type' })
  ).toBeInTheDocument()
  expect(localStorage.getItem(key)).toBe(desktop)
})

test('portrait keeps the landscape settings and supports keyboard detail access', async () => {
  setViewport(756)
  const landscape = JSON.stringify({ channel: true, content: true })
  localStorage.setItem(`${key}:tablet`, landscape)
  const user = userEvent.setup()
  renderLogs()
  await screen.findByText('member-1')
  expect(
    screen.queryByRole('columnheader', { name: 'Channel' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('columnheader', { name: 'Details' })
  ).not.toBeInTheDocument()
  const row = screen.getByRole('row', { name: /member-1/ })
  row.focus()
  await user.keyboard('{Enter}')
  expect(await screen.findByRole('dialog')).toHaveTextContent('req-tablet-1')
  expect(localStorage.getItem(`${key}:tablet`)).toBe(landscape)
})

test('when Details is shown, only the detail control opens the dialog', async () => {
  const user = userEvent.setup()
  renderLogs()
  await screen.findByText('member-2')
  const row = screen.getByRole('row', { name: /member-2/ })
  await user.click(within(row).getAllByRole('cell')[0])
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  await user.click(within(row).getByTitle('Click to view full details'))
  expect(await screen.findByRole('dialog')).toHaveTextContent('req-tablet-2')
})

test('switching from all logs to only mine refreshes the view options', async () => {
  setViewport(1133)
  const user = userEvent.setup()
  renderLogs()
  await screen.findByText('member-2')
  await user.click(screen.getByRole('button', { name: 'Mine' }))
  await screen.findByRole('columnheader', { name: 'Token' })
  await user.click(screen.getByRole('button', { name: 'View' }))
  await screen.findByRole('menuitemcheckbox', { name: 'Token' })
  expect(
    screen.queryByRole('menuitemcheckbox', { name: 'Request type' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('menuitemcheckbox', { name: 'Channel' })
  ).not.toBeInTheDocument()
})

test('non-admin tablet logs retain the token name and never offer admin columns', async () => {
  setViewport(1133)
  useAuthStore.getState().auth.setUser({ id: 2, role: 1, username: 'member-2' })
  const user = userEvent.setup()
  renderLogs()
  await screen.findAllByText('gpt-5')
  expect(
    screen.getByRole('columnheader', { name: 'Token' })
  ).toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'View' }))
  expect(
    await screen.findByRole('menuitemcheckbox', { name: 'Details' })
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('menuitemcheckbox', { name: 'Request type' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('menuitemcheckbox', { name: 'User' })
  ).not.toBeInTheDocument()
})
