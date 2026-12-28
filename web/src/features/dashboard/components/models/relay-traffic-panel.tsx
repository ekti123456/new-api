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
import { useQuery } from '@tanstack/react-query'
import { Activity, RefreshCw } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { IconBadge } from '@/components/ui/icon-badge'
import { Skeleton } from '@/components/ui/skeleton'
import { toIntlLocale } from '@/i18n/languages'
import { formatBytes } from '@/lib/format'
import { cn } from '@/lib/utils'

import { getRelayTraffic } from '../../api'
import type {
  RelayTrafficItem,
  RelayTrafficQuery,
  RelayTrafficTotals,
} from '../../types'

function total(row: RelayTrafficTotals) {
  return row.client_in + row.client_out + row.upstream_in + row.upstream_out
}

function groupName(item: RelayTrafficItem) {
  return item.username || `#${item.user_id}`
}

type Column = {
  label: string
  value: (row: RelayTrafficTotals) => number
  count?: boolean
}

export function RelayTrafficPanel({ username }: { username?: string }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [hours, setHours] = useState<RelayTrafficQuery['hours']>(24)
  const [group, setGroup] = useState<RelayTrafficQuery['group']>('user')
  const [filter, setFilter] = useState<{ id: number; name: string }>()
  const [images, setImages] = useState(false)
  const [page, setPage] = useState(1)
  const params: RelayTrafficQuery = {
    hours,
    group,
    page,
    username,
    user_id: filter?.id,
  }
  const query = useQuery({
    queryKey: ['dashboard-relay-traffic', params],
    queryFn: () => getRelayTraffic(params),
    staleTime: 15_000,
    refetchInterval: 60_000,
    retry: false,
  })
  const data = query.data
  const stats = data?.totals
  const ranges = [
    [1, t('Current hour')],
    [24, t('24 hours')],
    [168, t('7 days')],
    [720, t('30 days')],
  ] as const
  function chooseGroup(
    next: RelayTrafficQuery['group'],
    item?: RelayTrafficItem
  ) {
    setGroup(next)
    setFilter(item ? { id: item.user_id, name: groupName(item) } : undefined)
    setPage(1)
  }
  const headings: Column[] = [
    { label: t('Total traffic'), value: total },
    { label: t('Inbound traffic'), value: (r) => r.client_in + r.upstream_in },
    {
      label: t('Outbound traffic'),
      value: (r) => r.upstream_out + r.client_out,
    },
    { label: t('Compression savings'), value: (r) => r.compression_saved },
    {
      label: t('Reuse savings'),
      value: (r) => r.upload_saved + r.forward_saved,
    },
  ]
  const trafficColumns: Column[] = [
    { label: t('Requests'), value: (r) => r.requests, count: true },
    { label: t('WS turns'), value: (r) => r.ws_requests, count: true },
    { label: t('Failed'), value: (r) => r.failures, count: true },
    { label: t('Client upload'), value: (r) => r.client_in },
    { label: t('Sent upstream'), value: (r) => r.upstream_out },
    { label: t('From upstream'), value: (r) => r.upstream_in },
    { label: t('Client download'), value: (r) => r.client_out },
    { label: t('Total traffic'), value: total },
  ]
  const imageColumns: Column[] = [
    { label: t('Inline images'), value: (r) => r.image_bytes },
    { label: t('Compression savings'), value: (r) => r.compression_saved },
    { label: t('Upload reuse savings'), value: (r) => r.upload_saved },
    { label: t('Relay reuse savings'), value: (r) => r.forward_saved },
    { label: t('Reused images'), value: (r) => r.reused, count: true },
    { label: t('Cache misses'), value: (r) => r.misses, count: true },
  ]
  const columns = images ? imageColumns : trafficColumns
  const range =
    data &&
    [data.since, data.until]
      .map((ts) => new Date(ts * 1000).toLocaleString(locale))
      .join(' – ')
  return (
    <section
      aria-label={t('API body traffic')}
      className='min-w-0 overflow-hidden rounded-lg border'
    >
      <div className='flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3 sm:px-5'>
        <div className='flex min-w-0 items-center gap-2'>
          <IconBadge tone='info' size='sm'>
            <Activity />
          </IconBadge>
          <h3 className='text-sm font-semibold'>{t('API body traffic')}</h3>
        </div>
        <div className='flex items-center gap-1'>
          <div className='bg-muted flex rounded-lg p-0.5' title={range}>
            {ranges.map(([value, name]) => (
              <Button
                key={value}
                type='button'
                variant={hours === value ? 'outline' : 'ghost'}
                size='xs'
                aria-pressed={hours === value}
                onClick={() => {
                  setHours(value)
                  setPage(1)
                }}
              >
                {name}
              </Button>
            ))}
          </div>
          <Button
            variant='ghost'
            size='icon-sm'
            type='button'
            disabled={query.isFetching}
            aria-label={t('Refresh')}
            onClick={() => void query.refetch()}
          >
            <RefreshCw
              className={cn('size-3.5', query.isFetching && 'animate-spin')}
            />
          </Button>
        </div>
      </div>
      <div className='grid grid-cols-2 gap-3 border-b px-4 py-4 sm:grid-cols-3 sm:px-5 lg:grid-cols-5'>
        {headings.map(({ label, value }, i) => (
          <div
            key={label}
            className={cn('space-y-1', i === 0 && 'col-span-2 sm:col-span-1')}
          >
            <div className='text-muted-foreground text-xs font-medium'>
              {label}
            </div>
            {stats ? (
              <div
                title={`${value(stats).toLocaleString(locale)} B`}
                className={cn(
                  'text-lg font-semibold tracking-tight tabular-nums',
                  i >= 3 && value(stats) > 0 && 'text-success'
                )}
              >
                {formatBytes(value(stats), locale)}
              </div>
            ) : (
              <div className='h-7'>
                {query.isPending && <Skeleton className='h-7 w-20' />}
              </div>
            )}
          </div>
        ))}
      </div>
      <div className='flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 sm:px-5'>
        <div className='flex min-w-0 items-center gap-1'>
          {filter ? (
            <>
              <Button
                type='button'
                size='sm'
                variant='outline'
                onClick={() => chooseGroup('user')}
              >
                {t('Back')}
              </Button>
              <span className='ms-1 truncate text-sm font-medium'>
                {filter.name}
              </span>
            </>
          ) : (
            <>
              <Button
                type='button'
                size='sm'
                variant={group === 'user' ? 'secondary' : 'ghost'}
                aria-pressed={group === 'user'}
                onClick={() => chooseGroup('user')}
              >
                {t('By user')}
              </Button>
              <Button
                type='button'
                size='sm'
                variant={group === 'session' ? 'secondary' : 'ghost'}
                aria-pressed={group === 'session'}
                onClick={() => chooseGroup('session')}
              >
                {t('By session')}
              </Button>
            </>
          )}
        </div>
        <div className='flex items-center gap-1'>
          <Button
            type='button'
            size='sm'
            variant={!images ? 'secondary' : 'ghost'}
            aria-pressed={!images}
            onClick={() => setImages(false)}
          >
            {t('Traffic')}
          </Button>
          <Button
            type='button'
            size='sm'
            variant={images ? 'secondary' : 'ghost'}
            aria-pressed={images}
            onClick={() => setImages(true)}
          >
            {t('Image savings')}
          </Button>
        </div>
      </div>
      {query.isError && (
        <div
          role='alert'
          className='text-destructive px-4 py-4 text-center text-sm'
        >
          {t('Failed to load')}
        </div>
      )}
      {query.isPending && <Skeleton className='mx-4 mb-4 h-28' />}
      {data && !data.items.length && (
        <div className='text-muted-foreground px-4 py-6 text-center text-sm'>
          {t('No data')}
        </div>
      )}
      {!!data?.items.length && (
        <div className='overflow-x-auto'>
          <table className='w-full text-right text-xs whitespace-nowrap tabular-nums max-md:block'>
            <thead className='bg-muted/50 text-muted-foreground border-y max-md:sr-only'>
              <tr>
                <th
                  scope='col'
                  className='py-2 ps-5 pe-3 text-start font-medium'
                >
                  {group === 'user' ? t('User') : t('Session')}
                </th>
                {columns.map(({ label }) => (
                  <th
                    scope='col'
                    className='px-3 py-2 font-medium last:pe-5'
                    key={label}
                  >
                    {label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className='divide-y max-md:block max-md:border-t'>
              {data.items.map((item) => (
                <tr
                  key={`${item.user_id}/${item.session_tag}`}
                  className={cn(
                    'max-md:grid max-md:grid-cols-2 max-md:gap-x-5 max-md:gap-y-2 max-md:px-4 max-md:py-3',
                    group === 'user' &&
                      'hover:bg-muted/50 cursor-pointer focus-within:bg-muted/50'
                  )}
                  onClick={
                    group === 'user'
                      ? () => chooseGroup('session', item)
                      : undefined
                  }
                >
                  <th
                    scope='row'
                    className='text-start font-medium max-md:col-span-2 max-md:text-sm md:py-3 md:ps-5 md:pe-3'
                  >
                    {group === 'user' ? (
                      <button
                        className='text-primary max-w-44 cursor-pointer truncate rounded-sm align-middle hover:underline'
                        type='button'
                        title={`#${item.user_id}`}
                      >
                        {groupName(item)}
                      </button>
                    ) : (
                      <div className='flex items-center gap-2'>
                        {!filter && (
                          <span className='max-w-32 truncate'>
                            {groupName(item)}
                          </span>
                        )}
                        <span title={item.session_tag} className='font-mono'>
                          {item.session_tag.slice(0, 12) || t('Unattributed')}
                        </span>
                      </div>
                    )}
                  </th>
                  {columns.map(({ label, value, count }) => {
                    const n = value(item)
                    return (
                      <td
                        key={label}
                        title={
                          count ? undefined : `${n.toLocaleString(locale)} B`
                        }
                        className='max-md:flex max-md:flex-wrap max-md:justify-between max-md:gap-x-1 md:px-3 md:py-3 md:last:pe-5 md:last:font-semibold'
                      >
                        <span
                          aria-hidden
                          className='text-muted-foreground md:hidden'
                        >
                          {label}
                        </span>
                        {count
                          ? n.toLocaleString(locale)
                          : formatBytes(n, locale)}
                      </td>
                    )
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {(page > 1 || data?.has_more) && (
        <div className='flex items-center justify-end gap-2 border-t px-4 py-2'>
          <Button
            type='button'
            size='sm'
            variant='ghost'
            disabled={page === 1 || query.isFetching}
            onClick={() => setPage(page - 1)}
          >
            {t('Previous page')}
          </Button>
          <span className='text-xs tabular-nums'>{page}</span>
          <Button
            type='button'
            size='sm'
            variant='ghost'
            disabled={!data?.has_more || query.isFetching}
            onClick={() => setPage(page + 1)}
          >
            {t('Next page')}
          </Button>
        </div>
      )}
    </section>
  )
}
