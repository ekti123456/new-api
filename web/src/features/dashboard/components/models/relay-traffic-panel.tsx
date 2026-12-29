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
  const [origin, setOrigin] = useState<string>()
  const [view, setView] = useState<'traffic' | 'detail' | 'images'>('traffic')
  const images = view === 'images'
  const [page, setPage] = useState(1)
  const params: RelayTrafficQuery = {
    hours,
    group,
    page,
    username,
    user_id: filter?.id,
    access_url: origin,
  }
  const query = useQuery({
    queryKey: ['dashboard-relay-traffic', params],
    queryFn: () => getRelayTraffic(params),
    staleTime: 900,
    refetchInterval: 1000,
    refetchIntervalInBackground: false,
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
  const choices = [
    ['user', t('By user')],
    ['session', t('By session')],
    ['url', t('By URL')],
    ['route', t('By endpoint')],
  ] as const
  const firstColumn = {
    user: t('User'),
    session: t('Session'),
    url: t('Access URL'),
    route: t('Endpoint'),
  }[group]
  function chooseGroup(next: RelayTrafficQuery['group']) {
    setOrigin(undefined)
    if (next === 'user') setFilter(undefined)
    setGroup(next)
    setPage(1)
  }
  function drill(item: RelayTrafficItem) {
    if (group === 'user') {
      setFilter({ id: item.user_id, name: groupName(item) })
      setGroup('session')
    }
    if (group === 'url' && item.access_url) {
      setOrigin(item.access_url)
      setGroup('route')
    }
    setPage(1)
  }
  function canDrill(item: RelayTrafficItem) {
    return group === 'user' || (group === 'url' && Boolean(item.access_url))
  }
  function rowTitle(item: RelayTrafficItem) {
    if (group === 'session') {
      return (
        <div className='flex items-center gap-2'>
          {!filter && (
            <span className='max-w-32 truncate'>{groupName(item)}</span>
          )}
          <span title={item.session_tag} className='font-mono'>
            {item.session_tag.slice(0, 12) || t('Unattributed')}
          </span>
        </div>
      )
    }
    if (group === 'route') {
      return (
        <span className='block max-w-72 font-mono text-sm break-all whitespace-normal'>
          {item.route}
        </span>
      )
    }
    if (group === 'url' && !item.access_url) return t('Unknown')
    const name = group === 'user' ? groupName(item) : item.access_url
    return (
      <button
        type='button'
        title={group === 'user' ? `#${item.user_id}` : name}
        className='text-primary max-w-64 cursor-pointer truncate rounded-sm align-middle hover:underline'
      >
        {name}
      </button>
    )
  }
  const summary: Column[] = [
    { label: t('Total traffic'), value: total },
    { label: t('Inbound traffic'), value: (r) => r.client_in + r.upstream_in },
    {
      label: t('Outbound traffic'),
      value: (r) => r.upstream_out + r.client_out,
    },
  ]
  const headings: Column[] = images
    ? [
        { label: t('Inline images'), value: (r) => r.image_bytes },
        { label: t('Compression savings'), value: (r) => r.compression_saved },
        {
          label: t('Reuse savings'),
          value: (r) => r.upload_saved + r.forward_saved,
        },
      ]
    : summary
  const trafficColumns: Column[] = [
    { label: t('Requests'), value: (r) => r.requests, count: true },
    summary[1],
    summary[2],
    summary[0],
  ]
  const detailColumns: Column[] = [
    { label: t('WS turns'), value: (r) => r.ws_requests, count: true },
    { label: t('Failed'), value: (r) => r.failures, count: true },
    { label: t('Client upload'), value: (r) => r.client_in },
    { label: t('Sent upstream'), value: (r) => r.upstream_out },
    { label: t('From upstream'), value: (r) => r.upstream_in },
    { label: t('Client download'), value: (r) => r.client_out },
  ]
  const imageColumns: Column[] = [
    { label: t('Inline images'), value: (r) => r.image_bytes },
    { label: t('Repeated images'), value: (r) => r.repeated_image_bytes ?? 0 },
    { label: t('Compression savings'), value: (r) => r.compression_saved },
    { label: t('Upload reuse savings'), value: (r) => r.upload_saved },
    { label: t('Relay reuse savings'), value: (r) => r.forward_saved },
    { label: t('Reused images'), value: (r) => r.reused, count: true },
    { label: t('Cache misses'), value: (r) => r.misses, count: true },
  ]
  const columns = {
    traffic: trafficColumns,
    detail: detailColumns,
    images: imageColumns,
  }[view]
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
            disabled={query.isPending}
            aria-label={t('Refresh')}
            onClick={() => void query.refetch()}
          >
            <RefreshCw
              className={cn('size-3.5', query.isPending && 'animate-spin')}
            />
          </Button>
        </div>
      </div>
      <div className='grid grid-cols-3 gap-3 border-b px-4 py-4 sm:px-5'>
        {headings.map(({ label, value }, i) => (
          <div key={label} className='space-y-1'>
            <div className='text-muted-foreground text-sm font-medium'>
              {label}
            </div>
            {stats ? (
              <div
                title={`${value(stats).toLocaleString(locale)} B`}
                className={cn(
                  'text-base sm:text-xl font-semibold tracking-tight tabular-nums',
                  images && i > 0 && value(stats) > 0 && 'text-success'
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
        <div className='flex min-w-0 flex-wrap items-center gap-1'>
          {(filter || origin) && (
            <>
              <Button
                type='button'
                size='sm'
                variant='outline'
                onClick={() => chooseGroup(origin ? 'url' : 'user')}
              >
                {t('Back')}
              </Button>
              <span
                className='mx-1 max-w-52 truncate text-sm font-medium'
                title={origin || filter?.name}
              >
                {origin || filter?.name}
              </span>
            </>
          )}
          {!origin &&
            choices.map(
              ([value, label]) =>
                !(filter && value === 'user') && (
                  <Button
                    key={value}
                    size='sm'
                    type='button'
                    variant={group === value ? 'secondary' : 'ghost'}
                    aria-pressed={group === value}
                    onClick={() => chooseGroup(value)}
                  >
                    {label}
                  </Button>
                )
            )}
        </div>
        <div className='flex items-center gap-1'>
          <Button
            type='button'
            size='sm'
            variant={view === 'traffic' ? 'secondary' : 'ghost'}
            aria-pressed={view === 'traffic'}
            onClick={() => setView('traffic')}
          >
            {t('Traffic')}
          </Button>
          <Button
            type='button'
            size='sm'
            variant={view === 'detail' ? 'secondary' : 'ghost'}
            aria-pressed={view === 'detail'}
            onClick={() => setView('detail')}
          >
            {t('Transfer details')}
          </Button>
          <Button
            type='button'
            size='sm'
            variant={images ? 'secondary' : 'ghost'}
            aria-pressed={images}
            onClick={() => setView('images')}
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
          <table className='w-full text-right text-sm whitespace-nowrap tabular-nums max-md:block'>
            <thead className='bg-muted/50 text-muted-foreground border-y max-md:sr-only'>
              <tr>
                <th
                  scope='col'
                  className='py-2 ps-5 pe-3 text-start font-medium'
                >
                  {firstColumn}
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
                  key={
                    item.route ||
                    item.access_url ||
                    `${item.user_id}/${item.session_tag}`
                  }
                  className={cn(
                    'max-md:grid max-md:grid-cols-2 max-md:gap-x-5 max-md:gap-y-2 max-md:px-4 max-md:py-3',
                    canDrill(item) &&
                      'hover:bg-muted/50 cursor-pointer focus-within:bg-muted/50'
                  )}
                  onClick={canDrill(item) ? () => drill(item) : undefined}
                >
                  <th
                    scope='row'
                    className='text-start font-medium max-md:col-span-2 max-md:text-sm md:py-3 md:ps-5 md:pe-3'
                  >
                    {rowTitle(item)}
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
            disabled={page === 1 || query.isPending}
            onClick={() => setPage(page - 1)}
          >
            {t('Previous page')}
          </Button>
          <span className='text-xs tabular-nums'>{page}</span>
          <Button
            type='button'
            size='sm'
            variant='ghost'
            disabled={!data?.has_more || query.isPending}
            onClick={() => setPage(page + 1)}
          >
            {t('Next page')}
          </Button>
        </div>
      )}
    </section>
  )
}
