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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Network } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { IconBadge } from '@/components/ui/icon-badge'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { toIntlLocale } from '@/i18n/languages'
import { formatBytes } from '@/lib/format'
import { cn } from '@/lib/utils'

import { listInstanceNetworks, updateNetworkPolicy } from '../api'
import type { InstanceNetwork, InstanceNetworkPolicy } from '../types'

const networkKey = ['system-info', 'network'] as const
const gb = 1_000_000_000
const maxGB = Math.floor(Number.MAX_SAFE_INTEGER / gb)

function usage(bytes: number, locale?: string) {
  if (bytes < 1e12) return formatBytes(bytes, locale)
  return `${(bytes / 1e12).toLocaleString(locale, { maximumFractionDigits: 3 })} TB`
}

function rate(bytes: number, locale?: string) {
  let bits = bytes * 8
  const units = ['bps', 'kbps', 'Mbps', 'Gbps', 'Tbps']
  let unit = 0
  while (bits >= 1000 && unit < units.length - 1) {
    bits /= 1000
    unit++
  }
  return `${bits.toLocaleString(locale, { maximumFractionDigits: 2 })} ${units[unit]}`
}

function PolicyDialog({
  row,
  close,
}: {
  row: InstanceNetwork
  close: () => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [limit, setLimit] = useState(String(row.limit_bytes / gb))
  const [carry, setCarry] = useState(String(row.carry_bytes / gb))
  const [percent, setPercent] = useState(String(row.alert_percent))
  const [day, setDay] = useState(String(row.reset_day))
  const [direction, setDirection] = useState(row.direction)
  const save = useMutation({
    mutationFn: updateNetworkPolicy,
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: networkKey })
      close()
    },
  })
  function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (save.isPending) return
    save.mutate({
      node_name: row.node_name,
      limit_bytes: Math.round(Number(limit) * gb),
      carry_bytes: Math.round(Number(carry) * gb),
      alert_percent: Number(percent),
      reset_day: Number(day),
      direction,
    })
  }
  const modes: [InstanceNetworkPolicy['direction'], string][] = [
    ['both', t('Both directions')],
    ['outbound', t('Upload only')],
    ['inbound', t('Download only')],
  ]
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !save.isPending) close()
      }}
    >
      <DialogContent className='sm:max-w-md' aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle className='break-all'>
            {t('Usage alerts')} · {row.node_name}
          </DialogTitle>
        </DialogHeader>
        <form onSubmit={submit} className='space-y-4'>
          <div className='grid grid-cols-2 gap-4'>
            <label className='space-y-2 text-sm font-medium'>
              <span>{t('Allowance (GB)')}</span>
              <Input
                type='number'
                inputMode='decimal'
                min={0}
                max={maxGB}
                step='any'
                required
                value={limit}
                onChange={(e) => setLimit(e.target.value)}
              />
            </label>
            <label className='space-y-2 text-sm font-medium'>
              <span>{t('Alert at (%)')}</span>
              <Input
                type='number'
                min={1}
                max={100}
                required
                value={percent}
                onChange={(e) => setPercent(e.target.value)}
              />
            </label>
            <label className='space-y-2 text-sm font-medium'>
              <span>{t('Monthly reset day')}</span>
              <Input
                type='number'
                min={1}
                max={31}
                required
                value={day}
                onChange={(e) => setDay(e.target.value)}
              />
            </label>
            <label className='space-y-2 text-sm font-medium'>
              <span>{t('Prior usage (GB)')}</span>
              <Input
                type='number'
                inputMode='decimal'
                min={0}
                max={maxGB}
                step='any'
                required
                value={carry}
                onChange={(e) => setCarry(e.target.value)}
              />
            </label>
          </div>
          {Number(day) !== row.reset_day && (
            <p className='text-warning text-sm' role='status'>
              {t('Changing the reset day restarts the cycle counter.')}
            </p>
          )}
          <div className='bg-muted grid grid-cols-3 gap-1 rounded-lg p-1'>
            {modes.map(([id, label]) => (
              <Button
                type='button'
                size='sm'
                variant={id === direction ? 'outline' : 'ghost'}
                aria-pressed={id === direction}
                key={id}
                onClick={() => setDirection(id)}
              >
                {label}
              </Button>
            ))}
          </div>
          {save.isError && (
            <p role='alert' className='text-destructive text-sm'>
              {t('Failed to save')}
            </p>
          )}
          <DialogFooter>
            {row.limit_bytes > 0 && (
              <Button
                className='me-auto'
                variant='ghost'
                type='button'
                disabled={save.isPending}
                onClick={() =>
                  save.mutate({
                    node_name: row.node_name,
                    limit_bytes: 0,
                    alert_percent: row.alert_percent,
                    carry_bytes: row.carry_bytes,
                    direction: row.direction,
                    reset_day: row.reset_day,
                  })
                }
              >
                {t('Disable alerts')}
              </Button>
            )}
            <Button
              variant='outline'
              type='button'
              onClick={close}
              disabled={save.isPending}
            >
              {t('Cancel')}
            </Button>
            <Button
              type='submit'
              disabled={
                save.isPending || (row.limit_bytes === 0 && Number(limit) === 0)
              }
            >
              {t('Save')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function NetworkRow({
  row,
  edit,
  unavailable,
}: {
  row: InstanceNetwork
  edit: () => void
  unavailable: boolean
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [expanded, setExpanded] = useState(false)
  const valid = row.rate_ready && !row.stale && !unavailable
  const metrics = [
    {
      label: t('Upload bandwidth'),
      value: valid ? rate(row.out_per_second, locale) : '—',
      tip: valid ? `${formatBytes(row.out_per_second, locale)}/s` : undefined,
      tone: 'text-sky-600 dark:text-sky-400',
    },
    {
      label: t('Download bandwidth'),
      value: valid ? rate(row.in_per_second, locale) : '—',
      tip: valid ? `${formatBytes(row.in_per_second, locale)}/s` : undefined,
      tone: 'text-emerald-600 dark:text-emerald-400',
    },
    {
      label: t('Total uploaded'),
      value: usage(row.total_out, locale),
      tip: `${row.total_out.toLocaleString(locale)} B`,
    },
    {
      label: t('Total downloaded'),
      value: usage(row.total_in, locale),
      tip: `${row.total_in.toLocaleString(locale)} B`,
    },
    {
      label: t('Total usage'),
      value: usage(row.total_in + row.total_out, locale),
      tip: `${(row.total_in + row.total_out).toLocaleString(locale)} B`,
    },
  ]
  const percent =
    row.limit_bytes > 0 ? (row.used_bytes / row.limit_bytes) * 100 : 0
  const labels = {
    both: t('Both directions'),
    outbound: t('Upload only'),
    inbound: t('Download only'),
  }
  const reset = new Date(row.next_reset * 1000).toLocaleDateString(locale, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
  })
  return (
    <article className='space-y-3 px-4 py-4 sm:px-5' aria-label={row.node_name}>
      <div className='flex items-center justify-between gap-3'>
        <div className='flex min-w-0 flex-wrap items-center gap-2'>
          <h4
            className='truncate text-base font-semibold'
            title={row.node_name}
          >
            {row.node_name}
          </h4>
          {row.stale && (
            <span className='text-muted-foreground text-xs'>
              {t('Offline')}
            </span>
          )}
          {row.alert_level !== 0 && (
            <span
              role='status'
              className={cn(
                'rounded-md px-2 py-0.5 text-sm font-medium',
                row.alert_level === 2
                  ? 'bg-destructive/10 text-destructive'
                  : 'bg-amber-500/10 text-amber-700 dark:text-amber-400'
              )}
            >
              {row.alert_level === 2
                ? t('Allowance reached')
                : t('Usage warning')}
            </span>
          )}
        </div>
        <div className='flex shrink-0 items-center gap-1'>
          <Button
            type='button'
            variant='ghost'
            size='sm'
            aria-expanded={expanded}
            onClick={() => setExpanded(!expanded)}
          >
            {expanded ? t('Collapse') : t('Details')}
          </Button>
          <Button type='button' size='sm' variant='outline' onClick={edit}>
            {t('Usage alerts')}
          </Button>
        </div>
      </div>
      <dl className='grid grid-cols-3 gap-3'>
        {[metrics[0], metrics[1], metrics[4]].map((m) => (
          <div key={m.label} className='space-y-1'>
            <dt className='text-muted-foreground text-sm'>{m.label}</dt>
            <dd
              title={m.tip}
              className={cn(
                'text-base sm:text-xl font-semibold tabular-nums',
                m.tone
              )}
            >
              {m.value}
            </dd>
          </div>
        ))}
      </dl>
      {row.limit_bytes > 0 && (
        <div className='grid grid-cols-[auto_1fr_auto] items-center gap-x-3 gap-y-2 text-sm tabular-nums'>
          <span>
            {t('Cycle usage')} <span>{usage(row.used_bytes, locale)}</span> /{' '}
            {usage(row.limit_bytes, locale)}
          </span>
          <div
            role='progressbar'
            aria-label={t('Cycle usage')}
            aria-valuenow={Math.min(100, Math.round(percent))}
            aria-valuemin={0}
            aria-valuemax={100}
            className='bg-muted h-2 min-w-8 overflow-hidden rounded-full max-sm:col-span-3 max-sm:row-start-2'
          >
            <div
              className={cn(
                'h-full rounded-full bg-primary',
                row.alert_level === 1 && 'bg-amber-500',
                row.alert_level === 2 && 'bg-destructive'
              )}
              style={{ width: `${Math.min(100, percent)}%` }}
            />
          </div>
          <span className='col-start-3 font-medium'>
            {percent.toLocaleString(locale, { maximumFractionDigits: 1 })}%
          </span>
        </div>
      )}
      {expanded && (
        <dl className='grid grid-cols-2 gap-3 border-t pt-3 text-sm sm:grid-cols-3'>
          {[
            metrics[2],
            metrics[3],
            { label: t('Network interface'), value: row.interfaces },
            { label: t('Cycle upload'), value: usage(row.cycle_out, locale) },
            { label: t('Cycle download'), value: usage(row.cycle_in, locale) },
            {
              label: labels[row.direction],
              value: t('Next reset on {{date}}', { date: reset }),
            },
          ].map((m) => (
            <div key={m.label} className='space-y-1'>
              <dt className='text-muted-foreground'>{m.label}</dt>
              <dd className='font-medium break-all tabular-nums'>{m.value}</dd>
            </div>
          ))}
        </dl>
      )}
    </article>
  )
}

export function InstanceNetworkPanel() {
  const { t } = useTranslation()
  const [editing, setEditing] = useState<InstanceNetwork>()
  const query = useQuery({
    queryKey: networkKey,
    queryFn: ({ signal }) => listInstanceNetworks(signal),
    staleTime: 900,
    refetchInterval: 1000,
    refetchIntervalInBackground: false,
    retry: false,
  })
  const rows = query.data ?? []
  return (
    <section
      aria-label={t('Instance traffic')}
      className='overflow-hidden rounded-lg border'
    >
      <div className='flex items-center gap-2 border-b px-4 py-3 sm:px-5'>
        <IconBadge tone='info' size='sm'>
          <Network />
        </IconBadge>
        <h3 className='text-sm font-semibold'>{t('Instance traffic')}</h3>
      </div>
      {query.isPending && <Skeleton className='m-4 h-20' />}
      {query.isError && (
        <div role='alert' className='text-destructive p-4 text-center text-sm'>
          {t('Failed to load')}
        </div>
      )}
      {query.isSuccess && rows.length === 0 && (
        <div className='text-muted-foreground p-4 text-center text-sm'>
          {t('No instances have reported yet.')}
        </div>
      )}
      <div className='divide-y'>
        {rows.map((row) => (
          <NetworkRow
            key={row.node_name}
            row={row}
            unavailable={query.isError}
            edit={() => setEditing(row)}
          />
        ))}
      </div>
      {editing && (
        <PolicyDialog row={editing} close={() => setEditing(undefined)} />
      )}
    </section>
  )
}
