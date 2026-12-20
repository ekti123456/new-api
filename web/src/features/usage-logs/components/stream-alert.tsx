import { CircleAlert, Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  Popover,
  PopoverContent,
  PopoverTitle,
  PopoverTrigger,
} from '@/components/ui/popover'
import { cn } from '@/lib/utils'

import type { UsageLog } from '../data/schema'
import { parseLogOther } from '../lib/format'
import { getStreamIssue } from '../lib/stream-issue'
import { isTimingLogType } from '../lib/utils'
import type { LogOtherData } from '../types'

// Keep a single alert in the time cell when the Stream column is hidden.
export function LogTimeAlert({ log }: { log: UsageLog }) {
  if (!log.is_stream || !isTimingLogType(log.type)) return null
  const other = parseLogOther(log.other)
  return (
    <StreamAlert
      side='right'
      status={other?.stream_status}
      pending={other?.usage_pending_review}
    />
  )
}

export function StreamAlert(props: {
  status?: LogOtherData['stream_status']
  pending?: boolean
  side?: 'top' | 'right'
}) {
  const { t } = useTranslation()
  const issue = getStreamIssue(t, props.status, props.pending)
  if (!issue) return null
  const Icon = issue.warning ? Info : CircleAlert
  const color = issue.warning ? 'text-warning' : 'text-destructive'
  return (
    <Popover>
      <PopoverTrigger
        type='button'
        openOnHover
        delay={200}
        aria-label={issue.label}
        className={cn(
          'relative -my-1 inline-flex size-4 shrink-0 items-center justify-center rounded-sm outline-none after:absolute after:-inset-1 hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring',
          color
        )}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.stopPropagation()
          }
        }}
      >
        <Icon aria-hidden className='size-3.5' />
      </PopoverTrigger>
      <PopoverContent
        side={props.side ?? 'top'}
        className='w-fit max-w-[min(17rem,90vw)] gap-1'
        onClick={(event) => event.stopPropagation()}
      >
        <PopoverTitle className={cn('flex items-center gap-1.5', color)}>
          <Icon aria-hidden className='size-4 shrink-0' />
          {issue.label}
        </PopoverTitle>
        {issue.receipt && (
          <span className='text-foreground tabular-nums'>{issue.receipt}</span>
        )}
      </PopoverContent>
    </Popover>
  )
}
