import { VChart } from '@visactor/react-vchart'
import dayjs from 'dayjs'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { formatCacheHitRate } from '@/lib/cache-hit-rate'
import { formatChartTime, type TimeGranularity } from '@/lib/time'
import { useChartTheme } from '@/lib/use-chart-theme'
import { cn } from '@/lib/utils'
import { VCHART_OPTION } from '@/lib/vchart'

import type { CacheRatePoint } from '../types'

export function CacheRateTrend(props: {
  series: CacheRatePoint[]
  granularity?: TimeGranularity
  className?: string
}) {
  const { t } = useTranslation()
  const { resolvedTheme, themeReady } = useChartTheme()
  const spec = useMemo(() => {
    const values = props.series.map(({ ts, cache_hit_rate }) => ({
      timestamp: String(ts),
      rate: cache_hit_rate,
    }))
    const rates = values.flatMap(({ rate }) => (rate == null ? [] : [rate]))
    if (!rates.length) return null
    const color = resolvedTheme === 'dark' ? '#2dd4bf' : '#0d9488'
    const label = (time: string | number) =>
      props.granularity
        ? formatChartTime(Number(time), props.granularity)
        : dayjs.unix(Number(time)).format('MM-DD HH:mm')
    const tooltipContent = {
      title: { value: (d: { timestamp: string }) => label(d.timestamp) },
      content: [
        {
          key: t('Cache hit rate'),
          value: (d: { rate: number | null }) => formatCacheHitRate(d.rate),
        },
      ],
    }
    return {
      type: 'line' as const,
      data: [{ id: 'cacheRate', values }],
      xField: 'timestamp',
      yField: 'rate',
      animation: false as const,
      invalidType: 'break' as const,
      line: { style: { stroke: color, lineWidth: 2 } },
      point: {
        visible: true,
        style: {
          size: values.length === 1 ? 8 : 5,
          fill: color,
          stroke: resolvedTheme === 'dark' ? '#111827' : '#fff',
          lineWidth: 1.25,
        },
      },
      tooltip: { mark: tooltipContent, dimension: tooltipContent },
      axes: [
        {
          orient: 'bottom',
          label: {
            formatMethod: (time: string | number) =>
              props.granularity ? label(time) : label(time).slice(-5),
            autoHide: true,
            style: { fontSize: 10 },
          },
          tick: { visible: false },
        },
        {
          orient: 'left',
          zero: false,
          nice: false,
          min: Math.max(
            0,
            Math.min(90, Math.floor((Math.min(...rates) - 2) / 5) * 5)
          ),
          max: 100,
          label: {
            formatMethod: (value: number | string) =>
              formatCacheHitRate(Number(value)),
            style: { fontSize: 10 },
          },
          grid: {
            visible: true,
            style: {
              lineDash: [3, 3],
              stroke:
                resolvedTheme === 'dark'
                  ? 'rgba(255,255,255,.13)'
                  : 'rgba(15,23,42,.12)',
            },
          },
        },
      ],
    }
  }, [props.series, props.granularity, t, resolvedTheme])

  if (!spec) {
    return (
      <div
        className={cn(
          'text-muted-foreground flex h-24 items-center justify-center rounded-lg border text-sm',
          props.className
        )}
      >
        {t('No cache data available')}
      </div>
    )
  }
  return (
    <div
      className={cn('h-64', props.className)}
      role='img'
      aria-label={t('Cache hit rate trend')}
    >
      {themeReady && (
        <VChart
          key={resolvedTheme}
          spec={{
            ...spec,
            theme: resolvedTheme === 'dark' ? 'dark' : 'light',
            background: 'transparent',
          }}
          option={VCHART_OPTION}
        />
      )}
    </div>
  )
}
