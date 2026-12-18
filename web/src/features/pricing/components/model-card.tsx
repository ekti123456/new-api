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
import { ChevronRight, Copy } from 'lucide-react'
import { memo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard'
import { getLobeIcon } from '@/lib/lobe-icon'

import { DEFAULT_TOKEN_UNIT } from '../constants'
import {
  getDynamicDisplayGroupRatio,
  getDynamicPricingSummary,
} from '../lib/dynamic-price'
import { parseTags } from '../lib/filters'
import { isTokenBasedModel } from '../lib/model-helpers'
import { formatPrice, formatRequestPrice } from '../lib/price'
import type { PricingModel, TokenUnit } from '../types'
import { ModelBillingModeBadge } from './model-billing-mode-badge'
import { DynamicUnitPrice, ModelMultiplier } from './model-multiplier'
import { ModelPerfBadge, type ModelPerfBadgeData } from './model-perf-badge'

export interface ModelCardProps {
  model: PricingModel
  onClick: () => void
  priceRate?: number
  usdExchangeRate?: number
  tokenUnit?: TokenUnit
  showRechargePrice?: boolean
  selectedGroup?: string
  perf?: ModelPerfBadgeData
}

export const ModelCard = memo(function ModelCard(props: ModelCardProps) {
  const { t } = useTranslation()
  const { copyToClipboard } = useCopyToClipboard()
  const tokenUnit = props.tokenUnit ?? DEFAULT_TOKEN_UNIT
  const priceRate = props.priceRate ?? 1
  const usdExchangeRate = props.usdExchangeRate ?? 1
  const showRechargePrice = props.showRechargePrice ?? false
  const isTokenBased = isTokenBasedModel(props.model)
  const tokenUnitLabel = tokenUnit === 'K' ? '1K' : '1M'
  const tags = parseTags(props.model.tags)
  const groups = props.model.enable_groups || []
  const endpoints = props.model.supported_endpoint_types || []
  const modelIconKey = props.model.icon || props.model.vendor_icon
  const modelIcon = modelIconKey ? getLobeIcon(modelIconKey, 28) : null
  const initial = props.model.model_name?.charAt(0).toUpperCase() || '?'
  const hasCachedPrice = isTokenBased && props.model.cache_ratio != null
  const dynamicSummary = getDynamicPricingSummary(props.model, {
    tokenUnit,
    showRechargePrice,
    priceRate,
    usdExchangeRate,
    groupRatioMultiplier: getDynamicDisplayGroupRatio(
      props.model,
      props.selectedGroup
    ),
  })

  const primaryGroup =
    props.selectedGroup && groups.includes(props.selectedGroup)
      ? props.selectedGroup
      : groups[0]
  const otherLabels = [
    ...new Set([
      ...groups.filter((group) => group !== primaryGroup),
      ...endpoints,
      ...tags,
    ]),
  ]

  const handleCopy = (e: React.MouseEvent) => {
    e.stopPropagation()
    copyToClipboard(props.model.model_name || '')
  }

  let priceSummary: ReactNode
  if (dynamicSummary) {
    if (dynamicSummary.isSpecialExpression) {
      priceSummary = (
        <span className='min-w-0'>
          <span className='text-amber-700 dark:text-amber-300'>
            {t('Special billing expression')}
          </span>
          <code className='text-muted-foreground/70 mt-0.5 line-clamp-1 block font-mono text-[11px] break-all'>
            {dynamicSummary.rawExpression}
          </code>
        </span>
      )
    } else if (dynamicSummary.primaryEntries.length > 0) {
      priceSummary = dynamicSummary.primaryEntries.map((entry) => (
        <CardPrice key={entry.key} label={t(entry.shortLabel)}>
          <DynamicUnitPrice entry={entry} />
        </CardPrice>
      ))
    } else {
      priceSummary = (
        <span className='text-muted-foreground text-sm'>
          {t('Dynamic Pricing')}
        </span>
      )
    }
  } else if (isTokenBased) {
    const tokenPrice = (field: 'input' | 'output' | 'cache') =>
      formatPrice(
        props.model,
        field,
        tokenUnit,
        showRechargePrice,
        priceRate,
        usdExchangeRate,
        props.selectedGroup
      )
    priceSummary = (
      <>
        <CardPrice label={t('Input')}>{tokenPrice('input')}</CardPrice>
        <CardPrice label={t('Output')}>{tokenPrice('output')}</CardPrice>
        {hasCachedPrice && (
          <CardPrice label={t('Cache price')}>{tokenPrice('cache')}</CardPrice>
        )}
      </>
    )
  } else {
    priceSummary = (
      <CardPrice label={t('Per Request')}>
        {formatRequestPrice(
          props.model,
          showRechargePrice,
          priceRate,
          usdExchangeRate,
          props.selectedGroup
        )}
      </CardPrice>
    )
  }

  return (
    <div className='bg-card hover:border-foreground/20 @container flex min-w-0 flex-col rounded-xl border p-4 transition-colors sm:p-5'>
      <div className='grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 gap-y-4'>
        <div className='flex min-w-0 items-center gap-2.5'>
          <div className='bg-muted/45 flex size-10 shrink-0 items-center justify-center rounded-xl'>
            {modelIcon || (
              <span className='text-muted-foreground text-sm font-bold'>
                {initial}
              </span>
            )}
          </div>
          <div className='min-w-0 space-y-1'>
            <h3
              title={props.model.model_name}
              className='text-foreground truncate font-mono text-[15px] leading-5 font-bold'
            >
              {props.model.model_name}
            </h3>
            <div className='text-muted-foreground flex min-w-0 items-center gap-2 text-xs'>
              {primaryGroup && (
                <span className='truncate' title={primaryGroup}>
                  {primaryGroup}
                </span>
              )}
              <ModelBillingModeBadge model={props.model} className='shrink-0' />
            </div>
          </div>
        </div>
        <div className='col-span-2 flex min-w-0 flex-col gap-3.5'>
          {props.model.description && (
            <p
              title={props.model.description}
              className='text-muted-foreground truncate text-[13px] leading-5'
            >
              {props.model.description}
            </p>
          )}
          <div className='grid grid-cols-[repeat(auto-fit,minmax(min(4.25rem,100%),1fr))] items-start gap-x-3 gap-y-2'>
            {priceSummary}
          </div>
          <div className='text-muted-foreground flex min-w-0 flex-wrap items-center justify-between gap-2 text-xs'>
            <span
              title={otherLabels.join(' · ')}
              className='flex min-w-0 items-center gap-2'
            >
              {isTokenBased && <span>/{tokenUnitLabel}</span>}
              {endpoints[0] && (
                <span className='max-w-24 truncate'>{endpoints[0]}</span>
              )}
              {otherLabels.length > (endpoints[0] ? 1 : 0) && (
                <span>+{otherLabels.length - (endpoints[0] ? 1 : 0)}</span>
              )}
            </span>
            {dynamicSummary && dynamicSummary.modelMultiplier !== 1 && (
              <ModelMultiplier summary={dynamicSummary} />
            )}
          </div>
        </div>
        <div className='col-start-2 row-start-1 flex items-center gap-1'>
          <button
            type='button'
            onClick={props.onClick}
            aria-label={t('Details')}
            className='text-muted-foreground hover:text-foreground hover:bg-muted inline-flex h-8 items-center gap-1 rounded-lg border px-2 text-xs transition-colors'
          >
            <span className='hidden @min-[270px]:inline'>{t('Details')}</span>
            <ChevronRight className='size-3.5' />
          </button>
          <button
            type='button'
            onClick={handleCopy}
            title={t('Copy')}
            aria-label={t('Copy')}
            className='text-muted-foreground hover:text-foreground hover:bg-muted inline-flex size-8 items-center justify-center rounded-lg transition-colors'
          >
            <Copy className='size-3.5' />
          </button>
        </div>
      </div>
      <div className='flex-1' />
      <ModelPerfBadge perf={props.perf} className='mt-4 border-t pt-3.5' />
    </div>
  )
})

function CardPrice(props: { label: string; children: ReactNode }) {
  return (
    <div className='min-w-0 space-y-1'>
      <div className='text-muted-foreground text-xs'>{props.label}</div>
      <div className='text-foreground font-mono text-[15px] leading-5 font-semibold wrap-anywhere tabular-nums'>
        {props.children}
      </div>
    </div>
  )
}
