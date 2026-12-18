import { useTranslation } from 'react-i18next'

import { formatCacheHitRate } from '@/lib/cache-hit-rate'

import type { UsageLog } from '../data/schema'
import { logCacheUsage } from '../lib/cache-usage'
import { parseLogOther } from '../lib/format'

export function LogTokenCounts(props: { log: UsageLog; mobile?: boolean }) {
  const { t } = useTranslation()
  const prompt = props.log.prompt_tokens ?? 0
  const completion = props.log.completion_tokens ?? 0
  const usage = logCacheUsage(prompt, parseLogOther(props.log.other))
  const { read, write, rate } = usage
  if (!prompt && !completion && !read && !write) {
    return <span className='text-muted-foreground text-xs'>—</span>
  }
  return (
    <div className='flex min-w-0 flex-col items-start gap-0.5 tabular-nums'>
      <span className='font-mono text-xs leading-4 font-medium'>
        <span className='whitespace-nowrap'>{prompt.toLocaleString()} /</span>{' '}
        <span className='whitespace-nowrap'>{completion.toLocaleString()}</span>
      </span>
      {(read > 0 || write > 0 || rate !== null) && (
        <div className='text-muted-foreground flex flex-wrap items-baseline gap-x-1.5'>
          {(read > 0 || rate !== null) && (
            <span className='text-xs! leading-4! whitespace-nowrap'>
              {t('Cache')}↓ {read.toLocaleString()}
            </span>
          )}
          {write > 0 && (
            <span className='text-xs! leading-4! whitespace-nowrap'>
              ↑ {write.toLocaleString()}
            </span>
          )}
        </div>
      )}
      {props.mobile && rate !== null && <CacheRateValue usage={usage} />}
    </div>
  )
}

export function CacheRate(props: { log: UsageLog }) {
  const usage = logCacheUsage(
    props.log.prompt_tokens,
    parseLogOther(props.log.other)
  )
  if (usage.rate === null) {
    return <span className='text-muted-foreground'>—</span>
  }
  return <CacheRateValue usage={usage} />
}

function CacheRateValue(props: { usage: ReturnType<typeof logCacheUsage> }) {
  const { t } = useTranslation()
  const { read, input, rate } = props.usage
  return (
    <span
      className='inline-block font-mono text-xs leading-4 font-semibold whitespace-nowrap text-teal-700 tabular-nums dark:text-teal-300'
      title={`${t('Cache hit rate')} · ${read.toLocaleString()} / ${input.toLocaleString()}`}
    >
      {formatCacheHitRate(rate)}
    </span>
  )
}
