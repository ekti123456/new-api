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
import { getRouteApi } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import {
  DataTablePage,
  DataTableRow,
  useDataTable,
} from '@/components/data-table'
import { useMediaQuery } from '@/hooks'
import { useTableUrlState } from '@/hooks/use-table-url-state'
import { cn } from '@/lib/utils'

import {
  DEFAULT_LOGS_DATA,
  LOG_TYPE_ALL_VALUE,
  LOG_TYPE_ENUM,
} from '../constants'
import type { UsageLog } from '../data/schema'
import { useColumnsByCategory } from '../lib/columns'
import { parseLogOther } from '../lib/format'
import { fetchLogsByCategory } from '../lib/utils'
import type { LogCategory } from '../types'
import { CommonLogsFilterBar } from './common-logs-filter-bar'
import { DetailsDialog } from './dialogs/details-dialog'
import { logRowInteraction } from './log-row-interaction'
import { TaskLogsFilterBar } from './task-logs-filter-bar'
import { UsageLogsMobileList } from './usage-logs-mobile-card'
import { useLogsViewScope } from './usage-logs-provider'

const route = getRouteApi('/_authenticated/usage-logs/$section')

const logTypeRowTint: Record<number, string> = {
  [LOG_TYPE_ENUM.ERROR]: 'bg-rose-50/40 dark:bg-rose-950/20',
  [LOG_TYPE_ENUM.REFUND]: 'bg-blue-50/30 dark:bg-blue-950/15',
}

// Warning tint for logs where a quota conversion saturated (admin-only marker).
// Takes precedence over the per-type tint since it flags a billing anomaly.
const quotaSaturationRowTint = 'bg-amber-50/60 dark:bg-amber-950/25'

function getColumnVisibilityStorageKey(
  logCategory: LogCategory,
  isAdmin: boolean
): string {
  return `usage-logs:${logCategory}:${isAdmin ? 'admin' : 'user'}:column-visibility`
}

function deserializeLogTypeFilter(value: unknown): unknown[] {
  if (!value) return []
  const values = Array.isArray(value) ? value : [value]
  return values.filter((item) => String(item) !== LOG_TYPE_ALL_VALUE)
}

// These widths also set the table's minimum width. Extra user-selected
// columns can scroll, while a long value in one row cannot push others offscreen.
const tabletColumns: Record<string, number> = {
  created_at: 109,
  channel: 64,
  user: 87,
  token_name: 110,
  request_type: 104,
  model_name: 130,
  is_stream: 86,
  prompt_tokens: 121,
  cache_hit_rate: 66,
  quota: 97,
  use_time: 94,
  content: 108,
}
const portraitColumns: Record<string, number> = {
  ...tabletColumns,
  created_at: 92,
  user: 63,
  token_name: 63,
  model_name: 99,
  prompt_tokens: 108,
  cache_hit_rate: 61,
  quota: 93,
  use_time: 90,
}
const tabletCells: Record<string, string> = {
  created_at: 'whitespace-normal',
  channel: '[&>div]:max-w-full [&>div>div]:max-w-full [&>div>div]:flex-wrap',
  user: '[&_button]:max-w-full',
  request_type: 'whitespace-normal wrap-anywhere [&>div]:max-w-full',
  token_name: '[&>div]:max-w-full',
  model_name: '[&>div]:max-w-full',
  prompt_tokens: 'whitespace-normal [&>div>div]:flex-wrap [&>div>div]:gap-y-0',
  quota: '[&_.inline-flex]:max-w-full [&_span.inline-flex]:px-1.5',
  content: '[&_button]:max-w-full',
}

interface UsageLogsTableProps {
  logCategory: LogCategory
}

export function UsageLogsTable({ logCategory }: UsageLogsTableProps) {
  const { t } = useTranslation()
  const { isAdminView: isAdmin } = useLogsViewScope()
  const isMobile = useMediaQuery('(max-width: 640px)')
  const isCommon = logCategory === 'common'
  const isTablet =
    useMediaQuery('(min-width: 641px) and (max-width: 1279px)') && isCommon
  const narrow = useMediaQuery('(max-width: 1023px)') && isTablet
  // The navigation takes a full column starting at 768px.
  const withNarrowSidebar =
    useMediaQuery('(min-width: 768px) and (max-width: 856px)') && isTablet
  const [selected, setSelected] = useState<UsageLog | null>(null)
  const searchParams = route.useSearch()

  const {
    columnFilters,
    onColumnFiltersChange,
    pagination,
    onPaginationChange,
    ensurePageInRange,
  } = useTableUrlState({
    search: route.useSearch(),
    navigate: route.useNavigate(),
    pagination: { defaultPage: 1, defaultPageSize: isMobile ? 20 : 100 },
    globalFilter: { enabled: false },
    columnFilters: [
      {
        columnId: 'created_at',
        searchKey: 'type',
        type: 'array' as const,
        deserialize: deserializeLogTypeFilter,
      },
      { columnId: 'model_name', searchKey: 'model', type: 'string' as const },
      { columnId: 'token_name', searchKey: 'token', type: 'string' as const },
      { columnId: 'group', searchKey: 'group', type: 'string' as const },
      ...(isAdmin
        ? [
            {
              columnId: 'channel',
              searchKey: 'channel',
              type: 'string' as const,
            },
            {
              columnId: 'username',
              searchKey: 'username',
              type: 'string' as const,
            },
          ]
        : []),
    ],
  })

  const { data, isLoading, isFetching } = useQuery({
    queryKey: [
      'logs',
      logCategory,
      isAdmin,
      pagination.pageIndex + 1,
      pagination.pageSize,
      columnFilters,
      searchParams,
      t,
    ],
    queryFn: async () => {
      const result = await fetchLogsByCategory({
        logCategory,
        isAdmin,
        page: pagination.pageIndex + 1,
        pageSize: pagination.pageSize,
        searchParams,
        columnFilters,
      })

      if (!result?.success) {
        toast.error(result?.message || t('Failed to load logs'))
        return DEFAULT_LOGS_DATA
      }

      return result.data || DEFAULT_LOGS_DATA
    },
    placeholderData: (previousData, previousQuery) => {
      if (
        previousQuery?.queryKey[1] === logCategory &&
        previousQuery.queryKey[2] === isAdmin
      ) {
        return previousData
      }
      return undefined
    },
  })

  const logs = data?.items || []
  const definitions = useColumnsByCategory(logCategory, isAdmin)
  const widths = narrow ? portraitColumns : tabletColumns
  const columns = isTablet
    ? definitions.map((column) => {
        const key =
          column.id ??
          ('accessorKey' in column ? String(column.accessorKey) : '')
        return { ...column, size: widths[key] ?? column.size }
      })
    : definitions
  const visibilityKey = getColumnVisibilityStorageKey(logCategory, isAdmin)
  let columnVisibilityStorageKey = visibilityKey
  if (isTablet) columnVisibilityStorageKey = `${visibilityKey}:tablet`
  if (narrow) columnVisibilityStorageKey = `${visibilityKey}:portrait`
  if (withNarrowSidebar) columnVisibilityStorageKey = `${visibilityKey}:compact`
  const initialColumnVisibility = {
    token_name: !isAdmin,
    request_type: false,
    is_stream: false,
    content: false,
    channel: !narrow,
    use_time: !withNarrowSidebar,
  }
  const isLoadingData = isLoading || (isFetching && !data)

  const { table } = useDataTable({
    data: logs as Record<string, unknown>[],
    columns: columns as ColumnDef<Record<string, unknown>>[],
    columnFilters,
    columnVisibilityStorageKey,
    initialColumnVisibility: isTablet ? initialColumnVisibility : undefined,
    pagination,
    enableRowSelection: false,
    onPaginationChange,
    onColumnFiltersChange,
    manualPagination: true,
    manualFiltering: true,
    totalCount: data?.total || 0,
    ensurePageInRange,
  })

  const openByRow = isCommon && !table.getColumn('content')?.getIsVisible()
  return (
    <>
      <DataTablePage
        table={table}
        columns={columns as ColumnDef<Record<string, unknown>>[]}
        isLoading={isLoadingData}
        isFetching={isFetching}
        emptyTitle={t('No Logs Found')}
        emptyDescription={t(
          'No usage logs available. Logs will appear here once API calls are made.'
        )}
        skeletonKeyPrefix='usage-log-skeleton'
        applyHeaderSize={!isCommon || isTablet}
        tableClassName={cn(
          isCommon &&
            'xl:[&_[data-slot=table]]:min-w-full! xl:[&_col]:w-auto! xl:max-[1408px]:[&_td]:px-1.5 xl:max-[1408px]:[&_th]:px-1.5',
          isTablet &&
            '[&_[data-slot=table]]:table-fixed! [&_[data-slot=table]_td]:px-1.5 [&_[data-slot=table]_th]:px-1.5',
          narrow &&
            '[&_td[data-column-id=user]_[data-slot=avatar]]:hidden [&_td[data-column-id=token_name]_svg]:hidden [&_td[data-column-id=prompt_tokens]_span]:text-xs!',
          '[&_[data-slot=table]]:text-[13px] [&_[data-slot=table]_td]:text-[13px] [&_[data-slot=table]_td_*]:text-[13px] [&_[data-slot=table]_th]:text-[13px] [&_[data-slot=table]_th_*]:text-[13px]'
        )}
        mobile={
          <UsageLogsMobileList
            onOpenDetails={openByRow ? setSelected : undefined}
            table={table}
            isLoading={isLoadingData}
            logCategory={logCategory}
          />
        }
        toolbar={
          isCommon ? (
            <CommonLogsFilterBar table={table} />
          ) : (
            <TaskLogsFilterBar table={table} logCategory={logCategory} />
          )
        }
        renderRow={(row) => {
          const logType = (row.original as Record<string, unknown>).type as
            | number
            | undefined
          let tintClass =
            isCommon && logType != null ? (logTypeRowTint[logType] ?? '') : ''
          if (isCommon && isAdmin) {
            const other = parseLogOther(
              ((row.original as Record<string, unknown>).other as string) ?? ''
            )
            if (other?.admin_info?.quota_saturation) {
              tintClass = quotaSaturationRowTint
            }
          }

          return (
            <DataTableRow
              key={row.id}
              row={row}
              {...logRowInteraction(
                openByRow
                  ? () => setSelected(row.original as unknown as UsageLog)
                  : undefined,
                t('Click to view full details')
              )}
              className={cn(
                'transition-colors',
                tintClass,
                openByRow &&
                  'cursor-pointer focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring'
              )}
              getColumnClassName={(id) =>
                cn(isCommon ? 'py-2' : 'py-3.5', isTablet && tabletCells[id])
              }
            />
          )
        }}
      />
      {selected && isCommon && logs.some((log) => log === selected) && (
        <DetailsDialog
          log={selected}
          isAdmin={isAdmin}
          open
          onOpenChange={(open) => {
            if (!open) setSelected(null)
          }}
        />
      )}
    </>
  )
}
