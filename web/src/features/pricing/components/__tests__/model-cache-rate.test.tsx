import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'

import { ModelPerfBadge } from '../model-perf-badge'

it('shows the measured cache percentage beside latency, throughput and status', () => {
  const perf = { avg_latency_ms: 13000, avg_tps: 46, success_rate: 99.3 }
  const { rerender } = render(
    <ModelPerfBadge perf={{ ...perf, cache_hit_rate: 99.93 }} />
  )
  expect(screen.getByText('13s')).toBeInTheDocument()
  expect(screen.getByText('46t')).toBeInTheDocument()
  expect(screen.getByTitle('Cache hit rate (last 24h)')).toHaveTextContent(
    '99.93%'
  )
  rerender(<ModelPerfBadge perf={{ ...perf, cache_hit_rate: 0 }} />)
  expect(screen.getByText('0%')).toBeInTheDocument()
  rerender(<ModelPerfBadge perf={perf} />)
  expect(screen.getByTitle('Cache hit rate (last 24h)')).toHaveTextContent('—')
})
