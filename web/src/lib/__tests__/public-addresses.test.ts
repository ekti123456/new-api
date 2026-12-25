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
import { describe, expect, it } from 'vitest'

import { resolveChatUrl } from '@/features/chat/lib/chat-links'
import { sendToFluent } from '@/features/chat/lib/send-to-fluent'
import { generateAffiliateLink } from '@/features/wallet/lib/affiliate'

import {
  normalizePublicAddress,
  otherApiAddresses,
  resolvePublicAddresses,
} from '../public-addresses'

const oldSite = 'https://legacy.example.org'
const site = 'https://portal.example.org'
const models = 'https://models.example.org:8443/proxy'
const split = resolvePublicAddresses(
  {
    server_address: `${site}/`,
    model_api_address: `  ${models}/v1/// `,
  },
  oldSite
)

describe('public address selection', () => {
  it('keeps invitation links separate from the API base', () => {
    expect(split).toEqual({
      siteUrl: site,
      modelUrl: models,
      openAIBaseUrl: `${models}/v1`,
    })
    expect(generateAffiliateLink('a+b', split.siteUrl)).toBe(
      `${site}/sign-up?aff=a%2Bb`
    )
  })

  it('supports old and nested status responses and an empty API setting', () => {
    expect(
      resolvePublicAddresses({ server_address: site }, oldSite).modelUrl
    ).toBe(site)
    expect(
      resolvePublicAddresses(
        { data: { serverAddress: site, modelApiAddress: models } },
        oldSite
      )
    ).toEqual(split)
    expect(
      resolvePublicAddresses(
        { server_address: site, model_api_address: '' },
        oldSite
      ).modelUrl
    ).toBe(site)
    expect(resolvePublicAddresses(null, oldSite).openAIBaseUrl).toBe(
      `${oldSite}/v1`
    )
  })

  it('does not export a local placeholder on a public site', () => {
    const status = {
      server_address: site,
      model_api_address: 'http://127.0.0.1:3000',
    }
    expect(resolvePublicAddresses(status, oldSite).modelUrl).toBe(site)
    expect(
      resolvePublicAddresses(status, 'http://localhost:5173').modelUrl
    ).toBe(status.model_api_address)
  })

  it.each([
    'ftp://example.org',
    'https://user:password@example.org',
    'https://example.org?token=x',
    'https://example.org/#test',
    'https://:123',
    'https://example.org:99999',
    'https://example.org/v1/v1',
    'https://example.org/path/v1/chat/completions',
    'https://example.org/v1beta/models/gemini:generateContent',
    'https://example.org/../proxy',
  ])(
    'rejects invalid base URL %s and safely falls back to the site',
    (value) => {
      expect(normalizePublicAddress(value, 'model')).toBeNull()
      expect(
        resolvePublicAddresses(
          { server_address: site, model_api_address: value },
          oldSite
        ).modelUrl
      ).toBe(site)
    }
  )

  it('keeps the first usable alternative and each distinct configured path', () => {
    const items = [
      models,
      `${models}/v1/`,
      'javascript:alert(1)',
      'http://localhost:3000',
      `${oldSite}/v1/`,
      oldSite,
      `${site}/proxy-a/v1/`,
      `${site}/proxy-b/v1`,
    ].map((url, index) => ({ url, index }))
    expect(otherApiAddresses(items, split.openAIBaseUrl, oldSite)).toEqual([
      { url: `${oldSite}/v1`, index: 4 },
      { url: `${site}/proxy-a/v1`, index: 6 },
      { url: `${site}/proxy-b/v1`, index: 7 },
    ])
  })
})

describe('local client address formats', () => {
  it.each(['cherryConfig', 'deepchatConfig', 'aionuiConfig'])(
    'uses the model root in %s',
    (config) => {
      const url = resolveChatUrl({
        template: `client://add?data={${config}}`,
        apiKey: 'sk-test',
        serverAddress: split.modelUrl,
      })
      const data = new URL(url).searchParams.get('data')
      expect(JSON.parse(atob(data ?? ''))).toMatchObject({
        baseUrl: models,
        apiKey: 'sk-test',
      })
    }
  )

  it('appends the path supplied by the template only once', () => {
    const url = resolveChatUrl({
      template: 'https://client.example.org/?baseURL={address}/v1&key={key}',
      serverAddress: split.modelUrl,
      apiKey: 'test',
    })
    expect(new URL(url).searchParams.get('baseURL')).toBe(`${models}/v1`)
    expect(new URL(url).searchParams.get('key')).toBe('sk-test')
  })

  it('sends FluentRead one key prefix and the model root', () => {
    const target = document.createElement('div')
    target.id = 'fluent-new-api-container'
    document.body.append(target)
    let received
    target.addEventListener('fluent:prefill', (event) => {
      received = (event as CustomEvent).detail
    })
    try {
      expect(sendToFluent('sk-test', split.modelUrl)).toBe(true)
      expect(received).toEqual({
        id: 'new-api',
        baseUrl: models,
        apiKey: 'sk-test',
      })
    } finally {
      target.remove()
    }
  })
})
