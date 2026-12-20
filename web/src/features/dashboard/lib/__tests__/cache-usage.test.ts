import { expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { getUserQuotaDates } from '../../api'
import { calculateDashboardStats, dashboardCacheSeries } from '../stats'

const hour = Math.floor(new Date(2026, 1, 3, 10).getTime() / 1000)
const rows = [
  {
    created_at: hour + 3600,
    cache_input_tokens: 1000,
    cache_read_tokens: 900,
    token_used: 1020,
    count: 1,
  },
  {
    created_at: hour,
    cache_input_tokens: 100,
    cache_read_tokens: 100,
    token_used: 110,
    count: 1,
  },
  {
    created_at: hour,
    cache_input_tokens: 900,
    cache_read_tokens: 0,
    token_used: 940,
    count: 2,
  },
  { created_at: hour - 3600, token_used: 91000, count: 100 },
]

it('weights by measured input tokens across models and time, preserving other totals', () => {
  expect(calculateDashboardStats(rows)).toMatchObject({
    cacheHitRate: 50,
    cacheInput: 2000,
    cacheRead: 1000,
    totalTokens: 93070,
    totalCount: 104,
  })
  expect(dashboardCacheSeries(rows, 'hour')).toEqual([
    { ts: hour - 3600, cache_hit_rate: null },
    { ts: hour, cache_hit_rate: 10 },
    { ts: hour + 3600, cache_hit_rate: 90 },
  ])
  expect(dashboardCacheSeries(rows, 'day')).toEqual([
    { ts: expect.any(Number), cache_hit_rate: 50 },
  ])
})

it('excludes legacy and invalid samples while retaining measured misses', () => {
  expect(calculateDashboardStats([]).cacheHitRate).toBeNull()
  expect(
    calculateDashboardStats([
      { created_at: hour, cache_input_tokens: 0, cache_read_tokens: 0 },
    ]).cacheHitRate
  ).toBeNull()
  expect(
    calculateDashboardStats([
      { created_at: hour, cache_input_tokens: 3, cache_read_tokens: 4 },
      { created_at: hour, cache_input_tokens: 30, cache_read_tokens: 0 },
    ]).cacheHitRate
  ).toBe(0)
})

it('keeps dashboard requests scoped to the signed-in user and passes admin filters through', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: rows } })
  const params = { start_timestamp: hour, end_timestamp: hour + 3600 }
  const mine = await getUserQuotaDates(params)
  expect(get).toHaveBeenLastCalledWith('/api/data/self', { params })
  expect(mine.data).toEqual(rows)
  const filtered = { ...params, username: 'reader' }
  await getUserQuotaDates(filtered, true)
  expect(get).toHaveBeenLastCalledWith('/api/data', { params: filtered })
})

it('keeps measured requests separate from input weighting and historical totals', () => {
  const values = calculateDashboardStats([
    {
      created_at: hour,
      count: 3,
      cache_input_tokens: 100,
      cache_read_tokens: 80,
      cache_sample_requests: 1,
      cache_hit_requests: 1,
    },
    {
      created_at: hour,
      count: 4,
      cache_input_tokens: 900,
      cache_read_tokens: 0,
      cache_sample_requests: 1,
      cache_hit_requests: 0,
    },
    { created_at: hour, count: 100 },
  ])
  expect(values).toMatchObject({
    totalCount: 107,
    cacheHitRate: 8,
    requestHitRate: 50,
    cacheHits: 1,
    cacheSamples: 2,
  })
  expect(calculateDashboardStats(rows).requestHitRate).toBeNull()
  expect(
    calculateDashboardStats([
      {
        created_at: hour,
        count: 1,
        cache_input_tokens: 7,
        cache_read_tokens: 0,
        cache_sample_requests: 1,
        cache_hit_requests: 0,
      },
    ]).requestHitRate
  ).toBe(0)
})
