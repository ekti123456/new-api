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
import type { SystemStatus } from '@/features/auth/types'

type AddressKind = 'site' | 'model'

function isLocalHostname(hostname: string): boolean {
  const host = hostname.replace(/\.$/, '')
  return (
    host === 'localhost' ||
    host.endsWith('.localhost') ||
    /^127(?:\.\d{1,3}){3}$/.test(host) ||
    host === '[::1]' ||
    host === '[::]' ||
    host === '0.0.0.0'
  )
}

function httpAddress(value: unknown): URL | null {
  if (typeof value !== 'string') return null
  const raw = value.trim()
  if (!/^https?:\/\/[^/]+/i.test(raw) || /[\s?#\\"'`$<>]/.test(raw)) {
    return null
  }
  try {
    const authority = raw.split('/')[2]
    const url = new URL(raw)
    if (
      authority.includes('@') ||
      authority.endsWith(':') ||
      url.port === '0' ||
      /(?:^|\/)\.{1,2}(?:\/|$)|[\\\r\n]/.test(decodeURIComponent(raw))
    ) {
      return null
    }
    return url
  } catch {
    return null
  }
}

const endpointPath =
  /\/(v1(beta[0-9]*|alpha[0-9]*)?|chat\/completions|responses|messages|embeddings|models)(\/|$)/i

/** Empty values inherit a default. Null signals a malformed setting. */
export function normalizePublicAddress(
  value: unknown,
  kind: AddressKind
): string | null {
  if (typeof value === 'string' && !value.trim()) return ''
  const url = httpAddress(value)
  if (!url) return null
  let path = url.pathname.replace(/\/+$/, '')
  if (kind === 'model') path = path.replace(/\/+v1$/, '')
  if (endpointPath.test(decodeURIComponent(path))) return null
  return url.origin + path
}

function pageOrigin() {
  if (typeof window === 'undefined' || window.location.origin === 'null') {
    return ''
  }
  return window.location.origin
}

function isUsable(url: string, origin: string): boolean {
  // Fresh installations default to localhost. Never export that placeholder
  // from a remote page, but keep it usable for local installations.
  return (
    !origin ||
    !isLocalHostname(new URL(url).hostname) ||
    isLocalHostname(new URL(origin).hostname)
  )
}

export function resolvePublicAddresses(
  status: SystemStatus | null,
  origin = pageOrigin()
) {
  const site = normalizePublicAddress(
    status?.server_address ??
      status?.serverAddress ??
      status?.data?.server_address ??
      status?.data?.serverAddress,
    'site'
  )
  const models = normalizePublicAddress(
    status?.model_api_address ??
      status?.modelApiAddress ??
      status?.data?.model_api_address ??
      status?.data?.modelApiAddress,
    'model'
  )
  const siteUrl = site && isUsable(site, origin) ? site : origin
  const modelUrl = models && isUsable(models, origin) ? models : siteUrl
  return { siteUrl, modelUrl, openAIBaseUrl: `${modelUrl}/v1` }
}

/** Keep each configured path for copying. Only ignore /v1 when comparing. */
export function otherApiAddresses<T extends { url: string }>(
  items: T[],
  primary: string,
  origin = pageOrigin()
): T[] {
  const seen = new Set([primary.replace(/\/v1$/, '')])
  const result: T[] = []
  if (!Array.isArray(items)) return result
  for (const item of items) {
    const url = httpAddress(item?.url)
    if (!url) continue
    const address = url.toString().replace(/\/+$/, '')
    const key = address.replace(/\/v1$/, '')
    if (seen.has(key) || !isUsable(address, origin)) continue
    seen.add(key)
    result.push({ ...item, url: address })
  }
  return result
}
