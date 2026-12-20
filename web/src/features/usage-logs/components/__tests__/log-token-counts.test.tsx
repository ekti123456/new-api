import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'

import { usageLogSchema } from '../../data/schema'
import { LogTokenCounts } from '../log-token-counts'

function renderCounts(prompt: number, other: Record<string, unknown>) {
  const log = usageLogSchema.parse({
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 2,
    content: '',
    prompt_tokens: prompt,
    completion_tokens: 206,
    other: JSON.stringify(other),
  })
  return render(<LogTokenCounts log={log} mobile />)
}

it('uses all input tokens as the denominator and preserves output counts', () => {
  const { container } = renderCounts(190484, {
    cache_tokens: 190348,
    cache_ratio: 0.1,
  })
  expect(container).toHaveTextContent('190,484 / 206')
  expect(container).toHaveTextContent('Cache↓ 190,348')
  expect(screen.getByText('99.93%')).toHaveAttribute(
    'title',
    expect.stringContaining('190,348 / 190,484')
  )
})

it('counts separate reads and writes once, without treating writes as hits', () => {
  const { container } = renderCounts(20, {
    claude: true,
    cache_tokens: 60,
    cache_write_tokens: 20,
    cache_creation_tokens_5m: 18,
    cache_creation_tokens_1h: 2,
  })
  expect(container).toHaveTextContent('60%')
  expect(container).toHaveTextContent('↑ 20')
})

it('prefers a measured billing snapshot to the wire format and unused local estimate', () => {
  renderCounts(100, {
    cache_tokens: 80,
    claude: true,
    usage_semantic: 'openai',
    admin_info: {
      usage_billing_path: 'billing-usage-openai',
      local_count_tokens: true,
    },
  })
  expect(screen.getByText('80%')).toBeInTheDocument()
})

it('uses an explicit normalized total when available', () => {
  renderCounts(50, {
    cache_tokens: 820,
    input_tokens_total: 1000,
    usage_semantic: 'anthropic',
  })
  expect(screen.getByText('82%')).toBeInTheDocument()
})

it('displays zero reads and zero rate for a valid input without cache fields', () => {
  const { container } = renderCounts(18308, {})
  expect(container).toHaveTextContent('Cache↓ 0')
  expect(screen.getByText('0%')).toHaveAttribute(
    'title',
    expect.stringContaining('0 / 18,308')
  )
})

it('excludes pending, estimated or impossible usage', () => {
  const { unmount } = renderCounts(100, { cache_tokens: 0 })
  expect(screen.getByText('0%')).toBeInTheDocument()
  unmount()
  for (const data of [
    { admin_info: { usage_billing_path: 'billing-usage-openai-estimated' } },
    { cache_tokens: 120 },
    { cache_tokens: 0, usage_pending_review: true },
    { cache_tokens: 0, cache_usage_unavailable: true },
  ]) {
    const row = renderCounts(100, data)
    expect(row.container).not.toHaveTextContent('%')
    row.unmount()
  }
})

it('keeps per-call, pending, and unavailable cache observations distinct', () => {
  for (const [data, expected] of [
    [
      { cache_usage_per_call: true, cache_usage_unavailable: true },
      'Billed per call',
    ],
    [{ usage_pending_review: true }, 'Pending review'],
    [{ cache_usage_unavailable: true }, 'Unknown'],
  ] as const) {
    const view = renderCounts(0, data)
    expect(view.container).toHaveTextContent(expected)
    expect(view.container).not.toHaveTextContent('0%')
    view.unmount()
  }
})
