import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import type { PricingModel } from '../../types'
import { ModelCard } from '../model-card'
import { ModelPerfBadge } from '../model-perf-badge'

const perf = {
  avg_latency_ms: 3530,
  avg_tps: 35.7,
  success_rate: 98.68,
  recent_success_rates: Array.from({ length: 24 }, (_, hour) =>
    hour === 0 ? 86 : 100
  ),
}

it('keeps availability, latency and throughput and shows only measured cache rates', () => {
  const { rerender } = render(
    <ModelPerfBadge perf={{ ...perf, cache_hit_rate: 99.93 }} />
  )
  expect(screen.getByText('3.53s')).toBeInTheDocument()
  expect(screen.getByText('35.7t/s')).toBeInTheDocument()
  expect(screen.getByText('98.68%')).toBeInTheDocument()
  expect(
    screen.getByRole('img', { name: 'Success rate' }).children
  ).toHaveLength(24)
  expect(screen.getByTitle('Cache hit rate (last 24h)')).toHaveTextContent(
    '99.93%'
  )
  rerender(<ModelPerfBadge perf={{ ...perf, cache_hit_rate: 0 }} />)
  expect(screen.getByText('0%')).toBeInTheDocument()
  rerender(<ModelPerfBadge perf={{ ...perf, cache_hit_rate: null }} />)
  expect(
    screen.queryByTitle('Cache hit rate (last 24h)')
  ).not.toBeInTheDocument()
  expect(screen.queryByText('Cache rate')).not.toBeInTheDocument()
})

it('keeps the cache price, measured rate, vendor, group and endpoint summaries distinct', async () => {
  const model: PricingModel = {
    id: 1,
    model_name: 'example-review',
    vendor_name: 'OpenAI',
    model_ratio: 1,
    completion_ratio: 6,
    quota_type: 0,
    enable_groups: ['Ultra', 'pro', 'standard', 'default'],
    supported_endpoint_types: [
      'openai',
      'openai-response',
      'third',
      'fourth',
      'fifth',
      'sixth',
    ],
    billing_mode: 'tiered_expr',
    billing_expr: 'tier("base", p * 0.125 + c * 0.75 + cr * 0.0125)',
  }
  const onClick = vi.fn()
  const user = userEvent.setup()
  render(
    <ModelCard
      model={model}
      onClick={onClick}
      perf={{ ...perf, cache_hit_rate: 91.17 }}
    />
  )
  expect(screen.getByText('OpenAI')).toBeVisible()
  expect(screen.getByText('No description available.')).toBeVisible()
  const prices = within(screen.getByRole('group', { name: 'Pricing' }))
  expect(prices.getByText('Cache Read')).toBeVisible()
  expect(prices.getByText('$0.0125')).toBeVisible()
  expect(prices.getAllByText('/ 1M')).toHaveLength(3)
  expect(screen.getByText('Ultra')).toBeVisible()
  expect(screen.getByText('+3')).toBeVisible()
  expect(screen.getByText('openai, openai-response')).toBeVisible()
  expect(screen.getByText('+4')).toBeVisible()
  expect(
    screen.getByLabelText('Performance metrics for the last 24 hours')
  ).toHaveTextContent('91.17%')
  await user.click(screen.getByRole('button', { name: 'Details' }))
  expect(onClick).toHaveBeenCalledTimes(1)
})
