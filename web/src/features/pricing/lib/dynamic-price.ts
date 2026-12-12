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
import { formatBillingCurrencyFromUSD } from '@/lib/currency'

import { TOKEN_UNIT_DIVISORS } from '../constants'
import type { PricingModel, TokenUnit } from '../types'
import {
  BILLING_PRICING_VARS,
  MATCH_EQ,
  SOURCE_PARAM,
  parseTiersFromExpr,
  splitBillingExprAndRequestRules,
  tryParseRequestRuleExpr,
  type BillingVar,
  type ParsedTier,
  type RequestRuleGroup,
} from './billing-expr'
import { getDisplayGroupRatio } from './model-helpers'

type DynamicPriceOptions = {
  tokenUnit: TokenUnit
  showRechargePrice?: boolean
  priceRate?: number
  usdExchangeRate?: number
  groupRatioMultiplier?: number
}

export type DynamicPriceEntry = {
  key: string
  field: string
  label: string
  shortLabel: string
  value: number
  formatted: string
  original?: string
  variable: BillingVar
}

type MarketplacePricing = {
  tiers: ParsedTier[]
  modelMultiplier: number | null
  requestRules: RequestRuleGroup[]
}

export type DynamicPricingSummary = MarketplacePricing & {
  options: DynamicPriceOptions
  tier: ParsedTier | null
  tierCount: number
  isSpecialExpression: boolean
  rawExpression: string
  entries: DynamicPriceEntry[]
  primaryEntries: DynamicPriceEntry[]
  secondaryEntries: DynamicPriceEntry[]
}

const PRIMARY_DYNAMIC_FIELDS = new Set(['inputPrice', 'outputPrice'])

export function isDynamicPricingModel(model: PricingModel): boolean {
  return (
    model.billing_mode === 'tiered_expr' &&
    Boolean(model.billing_expr || model.hide_tiered_pricing)
  )
}

export function getDynamicDisplayGroupRatio(
  model: PricingModel,
  selectedGroup?: string
): number {
  return getDisplayGroupRatio(model, selectedGroup)
}

function applyRechargeRate(
  price: number,
  showWithRecharge: boolean,
  priceRate: number,
  usdExchangeRate: number
): number {
  if (!showWithRecharge) return price
  return (price * priceRate) / usdExchangeRate
}

export function formatDynamicUnitPrice(
  valuePerMillionTokens: number,
  options: DynamicPriceOptions
): string {
  const groupRatio = options.groupRatioMultiplier ?? 1
  const priceRate = options.priceRate ?? 1
  const usdExchangeRate = options.usdExchangeRate ?? 1
  const priceUSD =
    (valuePerMillionTokens * groupRatio) /
    TOKEN_UNIT_DIVISORS[options.tokenUnit]
  const displayPrice = applyRechargeRate(
    priceUSD,
    options.showRechargePrice ?? false,
    priceRate,
    usdExchangeRate
  )

  return formatBillingCurrencyFromUSD(displayPrice, {
    digitsLarge: 4,
    digitsSmall: 6,
    abbreviate: false,
  })
}

// Only the marketplace knows the proposed request model. Never infer historical
// matches from it, or evaluate request headers, time or service tiers here.
export function getMarketplacePricing(model: PricingModel): MarketplacePricing {
  const unknown = { tiers: [], modelMultiplier: null, requestRules: [] }
  const raw = model.billing_expr?.trim()
  if (!raw) return unknown

  // Normalize compact operator spacing for the shared parser. Skip quoted
  // strings and preserve exponents such as 1e+3. A top-level ternary can
  // attach a multiplier to only one branch, so never lift it to all tiers.
  let depth = 0
  let branchOnly = false
  const expression = raw
    .replace(/^v1:\s*/, '')
    .replaceAll(
      /"(?:[^"\\]|\\.)*"|[()]|\s*(==|&&|\*|\?|:|\+(?=\s*[a-z]))\s*/g,
      (token, operator: string | undefined) => {
        if (token === '(') depth++
        if (token === ')') depth--
        if (operator === '?' && depth === 0) branchOnly = true
        return operator ? ` ${operator} ` : token
      }
    )

  const { billingExpr, requestRuleExpr } =
    splitBillingExprAndRequestRules(expression)
  const groups = tryParseRequestRuleExpr(requestRuleExpr)
  if (
    !groups ||
    /\bparam\s*\(/.test(billingExpr) ||
    (branchOnly && groups.length > 0)
  ) {
    return unknown
  }

  let tiers = parseTiersFromExpr(billingExpr)
  if (model.hide_tiered_pricing) {
    const fallback = tiers.at(-1)
    tiers = fallback && fallback.conditions.length === 0 ? [fallback] : []
  }
  if (!tiers.length) return unknown

  let modelMultiplier = 1
  const requestRules: RequestRuleGroup[] = []
  for (const group of groups) {
    if (
      !group.conditions.every(
        (condition) =>
          condition.source === SOURCE_PARAM &&
          condition.path === 'model' &&
          condition.mode === MATCH_EQ
      )
    ) {
      requestRules.push(group)
      continue
    }
    if (
      group.conditions.every(
        (condition) => condition.value === model.model_name
      )
    ) {
      modelMultiplier *= Number(group.multiplier)
      if (!Number.isFinite(modelMultiplier) || modelMultiplier < 0) {
        return unknown
      }
    }
  }
  return { tiers, modelMultiplier, requestRules }
}

export function getDynamicPriceEntries(
  tier: ParsedTier | null,
  options: DynamicPriceOptions,
  modelMultiplier: number | null
): DynamicPriceEntry[] {
  if (!tier || modelMultiplier === null) return []

  return BILLING_PRICING_VARS.flatMap((variable) => {
    if (!variable.field) return []
    const base = Number(tier[variable.field])
    const value = base * modelMultiplier
    if (!Number.isFinite(value) || base <= 0) return []

    return [
      {
        key: variable.key,
        field: variable.field,
        label: variable.label,
        shortLabel: variable.shortLabel,
        value,
        formatted: formatDynamicUnitPrice(value, options),
        original:
          modelMultiplier !== 1
            ? formatDynamicUnitPrice(base, options)
            : undefined,
        variable,
      },
    ]
  }).sort((a, b) => {
    const aPrimary = PRIMARY_DYNAMIC_FIELDS.has(a.field)
    const bPrimary = PRIMARY_DYNAMIC_FIELDS.has(b.field)
    if (aPrimary !== bPrimary) return aPrimary ? -1 : 1
    return 0
  })
}

export function getDynamicPricingSummary(
  model: PricingModel,
  options: DynamicPriceOptions
): DynamicPricingSummary | null {
  if (!isDynamicPricingModel(model)) return null

  const pricing = getMarketplacePricing(model)
  const { tiers, modelMultiplier } = pricing
  const tier = tiers[0] || null
  const entries = getDynamicPriceEntries(tier, options, modelMultiplier)
  const rawExpression = model.hide_tiered_pricing
    ? ''
    : model.billing_expr || ''

  return {
    ...pricing,
    options,
    tier,
    tierCount: model.hide_tiered_pricing ? 0 : tiers.length,
    isSpecialExpression: rawExpression.trim().length > 0 && tiers.length === 0,
    rawExpression,
    entries,
    primaryEntries: entries.filter((entry) =>
      PRIMARY_DYNAMIC_FIELDS.has(entry.field)
    ),
    secondaryEntries: entries.filter(
      (entry) => !PRIMARY_DYNAMIC_FIELDS.has(entry.field)
    ),
  }
}
