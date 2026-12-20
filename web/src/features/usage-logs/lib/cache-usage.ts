import { cacheHitRate } from '@/lib/cache-hit-rate'

import type { LogOtherData } from '../types'

export function logCacheUsage(prompt: number, other?: LogOtherData | null) {
  const read = other?.cache_tokens ?? 0
  const write = Math.max(
    other?.cache_write_tokens ?? 0,
    other?.cache_creation_tokens ?? 0,
    (other?.cache_creation_tokens_5m ?? 0) +
      (other?.cache_creation_tokens_1h ?? 0)
  )
  let input = prompt
  if (other?.input_tokens_total && other.input_tokens_total > 0) {
    input = other.input_tokens_total
  } else if (
    other?.usage_semantic === 'anthropic' ||
    (!other?.usage_semantic && other?.claude)
  ) {
    input += read + write
  }
  const billingPath = other?.admin_info?.usage_billing_path
  const unavailable =
    other?.usage_pending_review ||
    other?.cache_usage_per_call ||
    other?.cache_usage_unavailable ||
    (!billingPath && other?.admin_info?.local_count_tokens) ||
    billingPath === 'local' ||
    billingPath === 'pending_review' ||
    (typeof billingPath === 'string' && billingPath.endsWith('-estimated')) ||
    prompt < 0
  const rate = unavailable ? null : cacheHitRate(read, input)
  let status: 'pending' | 'per-call' | 'unknown' | 'measured' = 'measured'
  if (other?.usage_pending_review) status = 'pending'
  else if (other?.cache_usage_per_call) status = 'per-call'
  else if (rate === null) status = 'unknown'
  if (status !== 'measured') {
    return { read: 0, write: 0, input, rate: null, status }
  }
  return { read, write, input, rate, status }
}
