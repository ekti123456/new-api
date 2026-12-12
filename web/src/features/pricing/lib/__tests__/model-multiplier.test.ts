import { describe, expect, it } from 'vitest'

import type { PricingModel } from '../../types'
import { getDynamicPricingSummary } from '../dynamic-price'
import { sortModels } from '../filters'

const base = 'tier("base", p * 6 + c * 24 + cr * 0.6 + cc * 8 + cc1h * 12)'
const discount = '(param("model") == "demo" ? 0.5 : 1)'
const model: PricingModel = {
  id: 1,
  model_name: 'demo',
  model_ratio: 99,
  completion_ratio: 1,
  quota_type: 0,
  enable_groups: ['standard', 'pro'],
  group_ratio: { standard: 1, pro: 0.25 },
  billing_mode: 'tiered_expr',
  billing_expr: `${base} * ${discount}`,
}

describe('model square price calculation', () => {
  it('includes a model discount in input, output and cache rates and leaves priority conditional', () => {
    const summary = getDynamicPricingSummary(
      {
        ...model,
        billing_expr: `${model.billing_expr} * (param("service_tier") == "priority" ? 2 : 1)`,
      },
      { tokenUnit: 'M' }
    )
    expect(summary?.entries.map((entry) => entry.formatted)).toEqual([
      '$3',
      '$12',
      '$0.3',
      '$4',
      '$6',
    ])
    expect(summary?.modelMultiplier).toBe(0.5)
    expect(summary?.requestRules.map((rule) => rule.multiplier)).toEqual(['2'])
  })

  it('multiplies independent model factors, group, recharge and token unit exactly once', () => {
    const summary = getDynamicPricingSummary(
      {
        ...model,
        billing_expr: `v1:(${base}) * ${discount} * (param("model") == "demo" ? 3 : 1)`,
      },
      {
        tokenUnit: 'K',
        groupRatioMultiplier: 0.5,
        showRechargePrice: true,
        priceRate: 2,
        usdExchangeRate: 1,
      }
    )
    expect(summary?.modelMultiplier).toBe(1.5)
    expect(summary?.entries[0].formatted).toBe('$0.009')
    expect(summary?.entries[0].original).toBe('$0.006')
  })

  it.each([
    [base, 1, '$6'],
    ['tier("base",p*6+c*24)*(param("model")=="demo"?0.5:1)', 0.5, '$3'],
    [`${base} * (param("model") == "Demo" ? 0.5 : 1)`, 1, '$6'],
    [`${base} * (param("model") == "demo" ? 0 : 1)`, 0, '$0'],
    [`${base}*(param("model")=="demo"?1.6:1)`, 1.6, '$9.6'],
    [
      `${base} * (param("model") == "demo" && param("service_tier") == "fast" ? 2 : 1)`,
      1,
      '$6',
    ],
    [
      `${base} * (header("model") == "demo" ? 2 : 1) * (cn_off_peak() == true ? 0.5 : 1)`,
      1,
      '$6',
    ],
  ])(
    'resolves only model-only factors in %s',
    (expression, factor, expected) => {
      const summary = getDynamicPricingSummary(
        { ...model, billing_expr: expression },
        { tokenUnit: 'M' }
      )
      expect(summary?.modelMultiplier).toBe(factor)
      expect(summary?.entries[0].formatted).toBe(expected)
    }
  )

  it.each([
    '',
    `(len > 200000) ? tier("long", p * 12) : ${base} * ${discount}`,
    `${base} * (param("model") == "demo" ? 2 : 3)`,
    `len > 200000 ? tier("long", p * 12) : ${base} * ${discount}`,
  ])(
    'does not guess a multiplier for private or unsupported pricing "%s"',
    (expression) => {
      const summary = getDynamicPricingSummary(
        {
          ...model,
          billing_expr: expression,
          hide_tiered_pricing: !expression,
        },
        { tokenUnit: 'M' }
      )
      expect(summary?.modelMultiplier).toBeNull()
      expect(summary?.entries).toEqual([])
    }
  )

  it('keeps a wrapped multi-tier price and its independent model factor together', () => {
    const summary = getDynamicPricingSummary(
      {
        ...model,
        billing_expr: `(len <= 200000 ? ${base} : tier("long", p * 12 + c * 48)) * ${discount}`,
      },
      { tokenUnit: 'M' }
    )
    expect(summary?.tierCount).toBe(2)
    expect(summary?.entries[0].formatted).toBe('$3')
  })

  it('sorts by the displayed input price for the selected group', () => {
    const other = {
      ...model,
      model_name: 'other',
      billing_mode: 'ratio',
      model_ratio: 1,
      group_ratio: { standard: 1, pro: 1 },
    }
    expect(sortModels([model, other], 'price-low', 'standard')).toEqual([
      other,
      model,
    ])
    expect(sortModels([other, model], 'price-low', 'pro')).toEqual([
      model,
      other,
    ])
  })
})
