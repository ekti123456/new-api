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
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'

import {
  formatDynamicUnitPrice,
  type DynamicPriceEntry,
  type DynamicPricingSummary,
} from '../lib/dynamic-price'

export function DynamicUnitPrice(props: {
  entry: DynamicPriceEntry
  stacked?: boolean
}) {
  const { t } = useTranslation()
  const { formatted, original } = props.entry
  return (
    <span
      className={cn(
        'inline-flex items-baseline',
        props.stacked ? 'flex-col align-top' : 'flex-wrap gap-x-1.5'
      )}
    >
      <span>{formatted}</span>
      {original && original !== formatted && (
        <s
          className='text-muted-foreground text-xs font-normal'
          aria-label={`${t('Before model multiplier')} ${original}`}
        >
          {original}
        </s>
      )}
    </span>
  )
}

export function ModelMultiplier(props: {
  summary: DynamicPricingSummary | null
  compact?: boolean
}) {
  const { t } = useTranslation()
  const tooltipId = useId()
  const [open, setOpen] = useState(false)
  const summary = props.summary
  const multiplier = summary ? summary.modelMultiplier : 1
  const label = t('Extra model multiplier')
  if (multiplier === null) {
    return (
      <span className='text-muted-foreground text-xs'>
        {t('Depends on request')}
      </span>
    )
  }

  const factor = Number(multiplier.toPrecision(12))
  const value = `×${factor}`
  const badge = (
    <>
      {!props.compact && <span>{label}</span>}
      <span className='font-mono tabular-nums'>{value}</span>
    </>
  )
  const style =
    'inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium'
  if (multiplier === 1 || !summary?.tier) {
    return (
      <span className={cn(style, 'bg-muted text-muted-foreground')}>
        {badge}
      </span>
    )
  }

  const baseOptions = { ...summary.options, groupRatioMultiplier: 1 }
  const groupRatio = summary.options.groupRatioMultiplier ?? 1
  return (
    <Tooltip open={open} onOpenChange={setOpen}>
      <TooltipTrigger
        className={cn(
          style,
          'cursor-help bg-orange-100 text-orange-900 dark:bg-orange-500/15 dark:text-orange-200'
        )}
        aria-label={`${label} ${value}`}
        aria-describedby={open ? tooltipId : undefined}
        closeOnClick={false}
        onClick={(event) => {
          event.stopPropagation()
          setOpen(true)
        }}
      >
        {badge}
      </TooltipTrigger>
      <TooltipContent
        role='tooltip'
        id={tooltipId}
        className='block max-w-sm space-y-1.5 p-3'
      >
        <p className='font-medium'>
          {t('Prices include the model multiplier')}
        </p>
        <p>
          {t('Base Price')} × {label} × {t('Group Ratio')}
        </p>
        {summary.entries.map((entry) => {
          const base = formatDynamicUnitPrice(
            Number(summary.tier?.[entry.field]),
            baseOptions
          )
          return (
            <div
              key={entry.field}
              className='flex flex-wrap justify-between gap-x-4'
            >
              <span>{t(entry.shortLabel)}</span>
              <span className='font-mono'>
                {base} × {factor} × {groupRatio} = {entry.formatted}
              </span>
            </div>
          )
        })}
      </TooltipContent>
    </Tooltip>
  )
}
