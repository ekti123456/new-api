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
import { resolvePublicAddresses } from '@/lib/public-addresses'

export function resolveCCSwitchAddresses(
  app: string,
  status: SystemStatus | string | null,
  pageOrigin?: string
) {
  const { siteUrl, modelUrl, openAIBaseUrl } = resolvePublicAddresses(
    typeof status === 'string' ? { server_address: status } : status,
    pageOrigin
  )
  return {
    homepage: siteUrl,
    endpoint: app === 'codex' ? openAIBaseUrl : modelUrl,
  }
}

export function buildCCSwitchURL(
  app: string,
  name: string,
  models: Record<string, string>,
  apiKey: string,
  status: SystemStatus | string | null,
  pageOrigin?: string
): string {
  const { homepage, endpoint } = resolveCCSwitchAddresses(
    app,
    status,
    pageOrigin
  )
  const params = new URLSearchParams()
  params.set('resource', 'provider')
  params.set('app', app)
  params.set('name', app === 'codex' ? 'OpenAI' : name)
  if (app === 'codex') {
    params.set('codexModelProvider', 'OpenAI')
    // Keep the endpoint, model and API key in their existing link parameters.
    // The static TOML is ASCII and matches CC Switch's default Codex settings.
    const config = [
      'model_provider = "custom"',
      'model_reasoning_effort = "high"',
      '[model_providers.custom]',
      'wire_api = "responses"',
      'requires_openai_auth = true',
      'supports_websockets = true',
    ].join('\n')
    params.set('configFormat', 'toml')
    params.set('config', btoa(config))
  }
  params.set('endpoint', endpoint)
  params.set('apiKey', apiKey)
  for (const [k, v] of Object.entries(models)) {
    if (v) params.set(k, v)
  }
  params.set('homepage', homepage)
  params.set('enabled', 'true')
  return `ccswitch://v1/import?${params.toString()}`
}
