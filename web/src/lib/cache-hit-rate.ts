// Rates are percentages, not the cache price multiplier. A measured zero is
// different from a bucket with no input counts, e.g. from before the upgrade.
export function cacheHitRate(read: number, input: number): number | null {
  if (
    !Number.isSafeInteger(input) ||
    input <= 0 ||
    !Number.isSafeInteger(read) ||
    read < 0 ||
    read > input
  ) {
    return null
  }
  return Math.round((10000 * read) / input) / 100
}

export function formatCacheHitRate(rate: number | null | undefined): string {
  if (rate == null || !Number.isFinite(rate) || rate < 0 || rate > 100) {
    return '—'
  }
  return `${String(Number(rate.toFixed(2)))}%`
}
