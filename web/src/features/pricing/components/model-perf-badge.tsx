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
import { memo } from 'react'
import { useTranslation } from 'react-i18next'

import {
  formatLatency,
  formatThroughput,
  getSuccessRateDotClass,
} from '@/features/performance-metrics/lib/format'
import type { PerfModelSummary } from '@/features/performance-metrics/types'
import { formatCacheHitRate } from '@/lib/cache-hit-rate'
import { cn } from '@/lib/utils'

export type ModelPerfBadgeData = Omit<PerfModelSummary, 'model_name'>

export interface ModelPerfBadgeProps extends React.HTMLAttributes<HTMLDivElement> {
  perf: ModelPerfBadgeData | undefined
}

const statusSlots = Array.from({ length: 24 }, (_, slot) => slot)

export const ModelPerfBadge = memo(function ModelPerfBadge(
  props: ModelPerfBadgeProps
) {
  const { t } = useTranslation()
  const { perf } = props
  const latency = formatLatency(perf?.avg_latency_ms ?? 0)
  const throughput = formatThroughput(perf?.avg_tps ?? 0).replace(' t/s', 't/s')
  const success = perf?.success_rate
  const cache = formatCacheHitRate(perf?.cache_hit_rate)
  const rates = (perf?.recent_success_rates ?? [])
    .filter((rate) => Number.isFinite(rate) && rate >= 0 && rate <= 100)
    .slice(-statusSlots.length)
  const statusLabel = rates.length
    ? t('Success rate')
    : t('No performance data available')

  return (
    <div
      aria-label={t('Performance metrics for the last 24 hours')}
      className={cn(
        'flex w-full min-w-0 items-center justify-between gap-1 @min-[335px]/perf:gap-3',
        props.className
      )}
    >
      <dl className='flex min-w-0 items-start gap-1.5 text-xs tabular-nums @min-[282px]/perf:gap-2 @min-[310px]/perf:gap-3 @min-[370px]/perf:gap-5'>
        <div className='w-[76px] shrink-0 @min-[325px]/perf:w-24'>
          <dt
            title={t('Success rate')}
            className='text-muted-foreground flex items-center justify-between gap-1 text-[11px] leading-4'
          >
            <span className='truncate'>{t('Status')}</span>
            <span className='font-mono'>
              {success != null &&
              Number.isFinite(success) &&
              success >= 0 &&
              success <= 100
                ? `${success.toFixed(2)}%`
                : '—'}
            </span>
          </dt>
          <dd
            role='img'
            aria-label={statusLabel}
            title={statusLabel}
            className='mt-1 flex h-3 w-full items-center gap-px'
          >
            {rates.length ? (
              rates.map((rate, index) => (
                <span
                  key={statusSlots[index]}
                  aria-hidden
                  className={cn(
                    'h-full max-w-[3px] min-w-0 flex-1 rounded-xs',
                    getSuccessRateDotClass(rate)
                  )}
                />
              ))
            ) : (
              <span className='text-muted-foreground'>—</span>
            )}
          </dd>
        </div>
        <div title={t('Average latency')}>
          <dt className='text-muted-foreground text-[11px] leading-4'>
            {t('Latency short')}
          </dt>
          <dd className='mt-1 font-mono whitespace-nowrap'>{latency}</dd>
        </div>
        <div title={t('Throughput')}>
          <dt className='text-muted-foreground text-[11px] leading-4'>
            {t('Throughput short')}
          </dt>
          <dd className='mt-1 font-mono whitespace-nowrap'>{throughput}</dd>
        </div>
        {cache !== '—' && (
          <div title={t('Cache hit rate (last 24h)')}>
            <dt className='text-muted-foreground text-[11px] leading-4'>
              {t('Cache rate')}
            </dt>
            <dd className='mt-1 font-mono whitespace-nowrap'>{cache}</dd>
          </div>
        )}
      </dl>
      {props.children}
    </div>
  )
})
