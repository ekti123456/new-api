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
import { api } from '@/lib/api'

import type {
  FlowQuotaDataItem,
  FullSessionWindowsData,
  QuotaDataItem,
  ReferralRankingPage,
  ReferralRankingPeriod,
  UptimeGroupResult,
  UserAgentStatsData,
  PerformanceErrorsData,
  RelayTrafficData,
  RelayTrafficQuery,
  UserPerformanceAnomaliesData,
} from './types'

// ============================================================================
// Dashboard APIs
// ============================================================================

// ----------------------------------------------------------------------------
// Quota & Usage Data
// ----------------------------------------------------------------------------

// Get user quota data within a time range
// Admin users get all users' data by default.
export async function getUserQuotaDates(
  params: {
    start_timestamp: number
    end_timestamp: number
    default_time?: string
    username?: string
  },
  isAdmin = false
) {
  const endpoint = isAdmin ? '/api/data' : '/api/data/self'
  const res = await api.get<{ success: boolean; data: QuotaDataItem[] }>(
    endpoint,
    { params }
  )
  return res.data
}

// ----------------------------------------------------------------------------
// System Monitoring
// ----------------------------------------------------------------------------

export async function getUserQuotaDataByUsers(params: {
  start_timestamp: number
  end_timestamp: number
}) {
  const res = await api.get<{ success: boolean; data: QuotaDataItem[] }>(
    '/api/data/users',
    { params }
  )
  return res.data
}

export async function getReferralRankings(params: {
  period: ReferralRankingPeriod
  page: number
  pageSize: number
  startTimestamp?: number
  endTimestamp?: number
}) {
  const res = await api.get<{
    success: boolean
    data?: ReferralRankingPage
    message?: string
  }>('/api/data/referral-rankings', {
    params: {
      period: params.period,
      p: params.page,
      page_size: params.pageSize,
      ...(params.startTimestamp != null && params.endTimestamp != null
        ? {
            start_timestamp: params.startTimestamp,
            end_timestamp: params.endTimestamp,
          }
        : {}),
    },
  })
  return res.data
}

export async function getUserAgentStats(params: {
  start_timestamp: number
  end_timestamp: number
  username?: string
}) {
  const res = await api.get<{
    success: boolean
    data: UserAgentStatsData
  }>('/api/data/user-agents', { params })
  return res.data
}

export type PerformanceErrorQuery = {
  grouped?: boolean
  errorGroupId?: number
  startTimestamp?: number
  endTimestamp?: number
  username?: string
  errorType?: string
  errorCode?: string
  group?: string
  modelName?: string
  statusCode?: number
  page: number
  pageSize: number
}

export async function getPerformanceErrors(params: PerformanceErrorQuery) {
  const res = await api.get<{
    success: boolean
    message?: string
    data: PerformanceErrorsData
  }>('/api/data/performance-errors', {
    params: {
      p: params.page,
      page_size: params.pageSize,
      ...(params.grouped != null ? { grouped: params.grouped } : {}),
      ...(params.errorGroupId != null
        ? { error_group_id: params.errorGroupId }
        : {}),
      ...(params.startTimestamp != null
        ? { start_timestamp: params.startTimestamp }
        : {}),
      ...(params.endTimestamp != null
        ? { end_timestamp: params.endTimestamp }
        : {}),
      ...(params.username ? { username: params.username } : {}),
      ...(params.errorType ? { error_type: params.errorType } : {}),
      ...(params.errorCode ? { error_code: params.errorCode } : {}),
      ...(params.group ? { group: params.group } : {}),
      ...(params.modelName ? { model_name: params.modelName } : {}),
      ...(params.statusCode ? { status_code: params.statusCode } : {}),
    },
  })
  if (!res.data.success) {
    throw new Error(res.data.message || 'Unable to load performance errors')
  }
  return res.data
}

export async function clearPerformanceErrors() {
  const res = await api.delete<{
    success: boolean
    message?: string
    data: { deleted: number }
  }>('/api/data/performance-errors')
  if (!res.data.success) {
    throw new Error(res.data.message || 'Unable to clear performance errors')
  }
  return res.data
}

export async function getFullSessionWindows() {
  const res = await api.get<{
    success: boolean
    data: FullSessionWindowsData
  }>('/api/data/session-windows/full')
  return res.data
}

export async function getRelayTraffic(params: RelayTrafficQuery) {
  const result = await api.get<{ success: boolean; data: RelayTrafficData }>(
    '/api/data/relay-traffic',
    { params }
  )
  if (!result.data.success || !result.data.data) {
    throw new Error('Traffic data unavailable')
  }
  return result.data.data
}

export async function getUserPerformanceAnomalies(
  username: string | undefined,
  page: number,
  pageSize: number
) {
  const res = await api.get<{
    success: boolean
    data: UserPerformanceAnomaliesData
  }>('/api/data/user-performance-anomalies', {
    params: {
      ...(username ? { username } : {}),
      page,
      page_size: pageSize,
    },
  })
  return res.data
}

export type UserPerformanceAlertChannel = 'in_app' | 'email'

export async function sendUserPerformanceAlert(payload: {
  user_id: number
  channel: UserPerformanceAlertChannel
  title: string
  content: string
}) {
  const res = await api.post<{
    success: boolean
    message?: string
  }>('/api/data/user-performance-anomalies/contact', payload)
  return res.data
}

export async function getFlowQuotaDates(
  params: {
    start_timestamp: number
    end_timestamp: number
    default_time?: string
    username?: string
  },
  isAdmin = false
) {
  const endpoint = isAdmin ? '/api/data/flow' : '/api/data/flow/self'
  const res = await api.get<{
    success: boolean
    data?: FlowQuotaDataItem[]
    message?: string
  }>(endpoint, { params })
  return res.data
}

// Get uptime monitoring status for all services
export async function getUptimeStatus() {
  const res = await api.get<{ success: boolean; data: UptimeGroupResult[] }>(
    '/api/uptime/status'
  )
  return res.data
}
