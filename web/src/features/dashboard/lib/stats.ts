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
import dayjs from 'dayjs'

import type { QuotaDataItem } from '@/features/dashboard/types'
import { cacheHitRate } from '@/lib/cache-hit-rate'
import type { TimeGranularity } from '@/lib/time'

/**
 * Safe division: handles NaN and Infinity cases
 */
export function safeDivide(
  value: number,
  divisor: number,
  precision: number = 3
): number {
  const result = value / divisor
  if (!Number.isFinite(result)) return 0
  const factor = Math.pow(10, precision)
  return Math.round(result * factor) / factor
}

/**
 * Calculate aggregated statistics from quota data
 */
export function calculateDashboardStats(data: QuotaDataItem[]) {
  const totals = {
    totalQuota: 0,
    totalCount: 0,
    totalTokens: 0,
    cacheSamples: 0,
    cacheHits: 0,
    cacheInput: 0,
    cacheRead: 0,
  }
  for (const item of data) {
    totals.totalQuota += Number(item.quota) || 0
    totals.totalCount += Number(item.count) || 0
    totals.totalTokens += Number(item.token_used) || 0
    addCache(totals, item)
    const samples = Number(item.cache_sample_requests)
    const hits = Number(item.cache_hit_requests)
    if (
      cacheHitRate(hits, samples) !== null &&
      samples <= Number(item.count) &&
      cacheHitRate(
        Number(item.cache_read_tokens),
        Number(item.cache_input_tokens)
      ) !== null
    ) {
      totals.cacheSamples += samples
      totals.cacheHits += hits
    }
  }
  return {
    ...totals,
    cacheHitRate: cacheHitRate(totals.cacheRead, totals.cacheInput),
    requestHitRate: cacheHitRate(totals.cacheHits, totals.cacheSamples),
  }
}

function addCache(
  totals: { cacheRead: number; cacheInput: number },
  row: QuotaDataItem
) {
  const read = Number(row.cache_read_tokens)
  const input = Number(row.cache_input_tokens)
  if (cacheHitRate(read, input) === null) return
  totals.cacheRead += read
  totals.cacheInput += input
}

export function dashboardCacheSeries(
  rows: QuotaDataItem[],
  granularity: TimeGranularity
) {
  const buckets = new Map<number, { cacheInput: number; cacheRead: number }>()
  for (const row of rows) {
    const ts = dayjs.unix(row.created_at).startOf(granularity).unix()
    if (!Number.isFinite(ts)) continue
    const totals = buckets.get(ts) ?? { cacheInput: 0, cacheRead: 0 }
    addCache(totals, row)
    buckets.set(ts, totals)
  }
  return Array.from(buckets, ([ts, totals]) => ({
    ts,
    cache_hit_rate: cacheHitRate(totals.cacheRead, totals.cacheInput),
  })).sort((a, b) => a.ts - b.ts)
}
