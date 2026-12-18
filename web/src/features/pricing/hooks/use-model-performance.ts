import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'

import { getPerfMetricsSummary } from '@/features/performance-metrics/api'

export function useModelPerformance() {
  const perfQuery = useQuery({
    queryKey: ['perf-metrics-summary', 24],
    queryFn: () => getPerfMetricsSummary(24),
    staleTime: 60 * 1000,
    retry: false,
  })

  return useMemo(() => {
    const models = perfQuery.data?.data?.models ?? []
    return new Map(models.map((model) => [model.model_name, model]))
  }, [perfQuery.data])
}
