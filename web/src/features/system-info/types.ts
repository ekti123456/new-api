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
export type SystemInstanceStatus = 'online' | 'stale'

export type ResponsesWebSocketSnapshot = {
  node: string
  started_at: number
  connections: {
    current: number
    max_connections: number
    max_client_handshakes: number
    max_handshakes: number
    peak: number
    client_handshakes: number
    waiting_first: number
    active: number
    idle: number
    closing: number
    upstream_handshakes: number
    upstream_connections: number
    opened: number
    released: number
    dial_attempts: number
    dial_errors: number
    dial_canceled: number
    draining: boolean
    rejections: Record<string, number>
    release_reasons: Record<string, number>
  }
}

export type SystemInstanceInfo = {
  schema_version?: number
  node?: {
    name?: string
    source?: string
    manually_configured?: boolean
    should_configure_manually?: boolean
    [key: string]: unknown
  }
  role?: {
    is_master?: boolean
    [key: string]: unknown
  }
  runtime?: {
    version?: string
    goos?: string
    goarch?: string
    started_at?: number
    [key: string]: unknown
  }
  host?: {
    hostname?: string
    [key: string]: unknown
  }
  resources?: {
    cpu?: {
      usage_percent?: number
      [key: string]: unknown
    }
    memory?: {
      usage_percent?: number
      [key: string]: unknown
    }
    storage?: {
      total_bytes?: number
      used_bytes?: number
      free_bytes?: number
      used_percent?: number
      [key: string]: unknown
    }
    [key: string]: unknown
  }
  [key: string]: unknown
}

export type SystemInstance = {
  node_name: string
  status: SystemInstanceStatus
  stale_after_seconds: number
  started_at: number
  last_seen_at: number
  info?: SystemInstanceInfo
}

export type SystemInstanceListResponse = {
  success: boolean
  message: string
  data?: SystemInstance[]
}

export type SystemInstanceDeleteResponse = {
  success: boolean
  message: string
  data?: {
    deleted_count: number
  }
}

export type InstanceNetworkPolicy = {
  node_name: string
  limit_bytes: number
  carry_bytes: number
  alert_percent: number
  reset_day: number
  direction: 'both' | 'inbound' | 'outbound'
}

export type InstanceNetwork = InstanceNetworkPolicy & {
  interfaces: string
  sampled_at_ms: number
  total_in: number
  total_out: number
  in_per_second: number
  out_per_second: number
  rate_ready: boolean
  cycle_start: number
  cycle_in: number
  cycle_out: number
  used_bytes: number
  alert_level: 0 | 1 | 2
  stale: boolean
  next_reset: number
}
