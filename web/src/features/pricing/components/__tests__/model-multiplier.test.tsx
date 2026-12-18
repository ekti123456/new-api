import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { assert, expect, it, vi } from 'vitest'

import type { PricingModel } from '../../types'
import { ModelCard } from '../model-card'
import { ModelDetailsContent } from '../model-details'
import { PricingTable } from '../pricing-table'

// jsdom has no canvas for the performance tab's chart renderer.
vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))

const model: PricingModel = {
  id: 1,
  model_name: 'demo',
  model_ratio: 99,
  completion_ratio: 3,
  quota_type: 0,
  enable_groups: ['default', 'free'],
  group_ratio: { default: 1, free: 0 },
  billing_mode: 'tiered_expr',
  billing_expr:
    'tier("base", p * 6 + c * 18 + cr * 1 + cc * 8) * (param("model") == "demo" ? 0.5 : 1) * (param("service_tier") == "priority" ? 2 : 1)',
}

it('shows the discounted price and its original on the card, with a keyboard accessible calculation', async () => {
  const user = userEvent.setup()
  render(<ModelCard model={model} selectedGroup='default' onClick={() => {}} />)
  expect(screen.getByText('$3')).toBeVisible()
  expect(screen.getByText('$6').tagName).toBe('S')
  expect(screen.getByText('$9')).toBeVisible()
  await user.tab()
  expect(screen.getByRole('button', { name: 'Copy model name' })).toHaveFocus()
  await user.tab()
  expect(
    screen.getByRole('button', { name: /Extra model multiplier.*×0.5/ })
  ).toHaveFocus()
  expect(await screen.findByRole('tooltip')).toHaveTextContent(
    '$6 × 0.5 × 1 = $3'
  )
})

it('lists model multipliers separately, with neutral defaults and no guess for hidden pricing', () => {
  render(
    <PricingTable
      selectedGroup='default'
      models={[
        model,
        {
          ...model,
          id: 2,
          model_name: 'regular',
          billing_mode: 'ratio',
          model_ratio: 3,
        },
        {
          ...model,
          id: 3,
          model_name: 'private',
          hide_tiered_pricing: true,
          billing_expr: '',
        },
      ]}
    />
  )
  expect(
    screen.getByRole('columnheader', { name: 'Extra model multiplier' })
  ).toBeVisible()
  const rows = screen.getAllByRole('row')
  expect(within(rows[1]).getByText('×0.5')).toBeVisible()
  const input = within(rows[1]).getByText('$3')
  expect(input).toBeVisible()
  // Keep the two original prices below their rates within the price column.
  expect(input.parentElement).toHaveClass('flex-col')
  expect(within(rows[1]).getByText('$6').tagName).toBe('S')
  expect(within(rows[1]).getByText('$0.5')).toBeVisible()
  expect(within(rows[2]).getByText('×1')).toBeVisible()
  expect(within(rows[3]).getByText('Depends on request')).toBeVisible()
})

it.each([false, true])(
  'applies the model multiplier once across the overview, tiers and groups when hide_tiered_pricing is %s',
  (hidden) => {
    const client = new QueryClient({
      defaultOptions: { queries: { enabled: false, retry: false } },
    })
    const view = render(
      <QueryClientProvider client={client}>
        <ModelDetailsContent
          model={{ ...model, hide_tiered_pricing: hidden }}
          groupRatio={{ default: 1, free: 0 }}
          usableGroup={{
            default: { desc: 'Default', ratio: 1 },
            free: { desc: 'Free', ratio: 0 },
          }}
          endpointMap={{}}
          autoGroups={[]}
          priceRate={1}
          usdExchangeRate={1}
          tokenUnit='M'
        />
      </QueryClientProvider>
    )
    expect(screen.getByText(/service_tier.*priority/)).toBeVisible()
    expect(screen.queryByText(/model = demo/)).not.toBeInTheDocument()
    expect(screen.getByText('$8').tagName).toBe('S')
    const tables = screen.getAllByRole('table')
    expect(tables).toHaveLength(hidden ? 1 : 3)
    const groups = tables.at(-1)
    assert.isDefined(groups)
    const rows = within(groups).getAllByRole('row')
    const freeRow = rows.at(-1)
    assert.isDefined(freeRow)
    expect(within(freeRow).getAllByText('$0')).toHaveLength(4)
    expect(screen.getAllByText('$3').length).toBeGreaterThanOrEqual(
      hidden ? 2 : 4
    )
    expect(screen.getAllByText('$4').length).toBeGreaterThanOrEqual(
      hidden ? 2 : 4
    )
    view.unmount()
    client.clear()
  }
)
