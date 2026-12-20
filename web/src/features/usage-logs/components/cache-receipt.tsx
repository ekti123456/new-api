import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'

import type { LogOtherData } from '../types'

type ReceiptProps = {
  isAdmin: boolean
  other?: LogOtherData | null
}

export function CacheReceipt(props: ReceiptProps) {
  const { t, i18n } = useTranslation()
  if (!props.isAdmin || !props.other) return null
  const info = props.other.admin_info
  const round = info?.ws_round
  const id = round?.handshake_request_id
  const history = info?.responses_history
  const usage = info?.internal_search_usage
  const changed = history && history.received !== history.forwarded
  if (!round && !changed && !props.other.cache_usage_per_call) return null
  const counters = usage
    ? ([
        [t('Input Tokens'), usage.input_tokens],
        [t('Cache Read'), usage.cached_tokens],
        [t('Output Tokens'), usage.output_tokens],
      ] as const)
    : []
  return (
    <div className='bg-muted/40 grid min-w-0 gap-2 rounded-md px-3 py-2 text-sm tabular-nums'>
      {round && (
        <div className='min-w-0'>
          <div className='flex flex-wrap items-baseline justify-between gap-x-3'>
            <span className='font-medium'>WebSocket</span>
            {round.link === 'signed_round' ? (
              <span>
                {t('Turn {{turn}} · Attempt {{attempt}}', {
                  turn: round.turn,
                  attempt: round.attempt,
                })}
              </span>
            ) : (
              <span>{t('Handshake only')}</span>
            )}
          </div>
          {id && id !== round.request_id && (
            <div className='flex min-w-0 items-center gap-1.5'>
              <span className='text-muted-foreground shrink-0'>
                {t('Handshake ID')}
              </span>
              <span
                className='min-w-0 flex-1 truncate text-right font-mono'
                title={id}
              >
                {id.length > 15 ? `${id.slice(0, 6)}…${id.slice(-8)}` : id}
              </span>
              <CopyButton
                value={id}
                className='size-7'
                iconClassName='size-3.5'
              />
            </div>
          )}
        </div>
      )}
      {changed && (
        <div className='flex flex-wrap justify-between gap-x-3'>
          <span>{t('History in / out')}</span>
          <span>
            {history.received} / {history.forwarded}
          </span>
        </div>
      )}
      {props.other.cache_usage_per_call && (
        <>
          <div className='flex justify-between gap-x-3'>
            <span className='font-medium'>{t('Internal search usage')}</span>
            {!usage && <span>{t('Unknown')}</span>}
          </div>
          {usage && (
            <dl className='grid grid-cols-3 gap-2'>
              {counters.map(([label, count]) => (
                <div key={label} className='min-w-0'>
                  <dt className='text-muted-foreground'>{label}</dt>
                  <dd className='font-medium break-all'>
                    {count.toLocaleString(i18n.language)}
                  </dd>
                </div>
              ))}
            </dl>
          )}
        </>
      )}
    </div>
  )
}
