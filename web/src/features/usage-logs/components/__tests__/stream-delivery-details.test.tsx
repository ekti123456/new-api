import assert from 'node:assert/strict'
import { test } from 'node:test'

import { createInstance } from 'i18next'
import { renderToStaticMarkup } from 'react-dom/server'
import { I18nextProvider, initReactI18next } from 'react-i18next'

import zh from '@/i18n/locales/zh.json'

import { StreamDeliveryDetails } from '../stream-delivery-details'

test('incomplete generation remains visible alongside successful terminal delivery and upstream usage', async () => {
  const translations = createInstance()
  await translations
    .use(initReactI18next)
    .init({ lng: 'zh', resources: { zh } })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={translations}>
      <StreamDeliveryDetails
        delivery={{
          terminal_event: 'response.incomplete',
          response_status: 'incomplete',
          incomplete_reason: 'max_output_tokens',
          terminal_write: 'flushed',
          usage_source: 'upstream',
          client_canceled_at_unix_ms: 1789100000000,
        }}
      />
    </I18nextProvider>
  )
  for (const value of [
    'response.incomplete',
    'max_output_tokens',
    'flushed',
    'upstream',
    '1789100000000',
    '响应状态',
    '不代表客户端已收到',
  ]) {
    assert.ok(html.includes(value), value)
  }
  assert.ok(!html.includes('completed'))
})

test('old logs without delivery details do not invent a successful delivery', () => {
  assert.equal(renderToStaticMarkup(<StreamDeliveryDetails />), '')
})

test('late usage is distinguished from a delivered terminal in Chinese', async () => {
  const translations = createInstance()
  await translations
    .use(initReactI18next)
    .init({ lng: 'zh', resources: { zh } })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={translations}>
      <StreamDeliveryDetails
        delivery={{
          terminal_write: 'skipped',
          usage_source: 'upstream',
          usage_after_cancel: true,
        }}
      />
    </I18nextProvider>
  )
  assert.match(html, /断连后收到最终用量/)
  assert.match(html, /skipped/)
  assert.doesNotMatch(html, /flushed/)
  assert.doesNotMatch(html, /本地写出|首次写出|断连至开始收尾/)
})

test('zero bytes and a delayed start of usage collection are explicit', async () => {
  const translations = createInstance()
  await translations
    .use(initReactI18next)
    .init({ lng: 'zh', resources: { zh } })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={translations}>
      <StreamDeliveryDetails
        delivery={{
          downstream_bytes: 0,
          client_canceled_at_unix_ms: 1000,
          usage_drain_started_at_unix_ms: 32250,
          terminal_received_at_unix_ms: 32423,
          usage_after_cancel: true,
          terminal_write: 'skipped',
          usage_source: 'upstream',
        }}
      />
    </I18nextProvider>
  )
  assert.match(html, /本地写出/)
  assert.match(html, />0 B</)
  assert.match(html, /断连至开始收尾/)
  assert.match(html, /31250 ms/)
  assert.match(html, /断连后收到最终用量 · 31\.42 s/)
  assert.doesNotMatch(html, /首次写出|写入成功/)
})

test('a partial write stays visible when the terminal was skipped', async () => {
  const translations = createInstance()
  await translations.use(initReactI18next).init({ lng: 'en', resources: {} })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={translations}>
      <StreamDeliveryDetails
        delivery={{
          downstream_bytes: 103,
          first_downstream_write_at_unix_ms: 1789100000000,
          client_canceled_at_unix_ms: 1789100005000,
          usage_drain_started_at_unix_ms: 1789100005000,
          terminal_write: 'skipped',
        }}
      />
    </I18nextProvider>
  )
  assert.match(html, /103 B/)
  assert.match(html, /1789100000000/)
  assert.match(html, /skipped/)
  assert.doesNotMatch(html, /Disconnect to usage collection|flushed/)
})

test('missing usage and write failure are shown without exposing markup', async () => {
  const translations = createInstance()
  await translations.use(initReactI18next).init({ lng: 'en', resources: {} })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={translations}>
      <StreamDeliveryDetails
        delivery={{
          terminal_write: 'failed',
          usage_source: 'missing',
          incomplete_reason: '<script>bad</script>',
        }}
      />
    </I18nextProvider>
  )
  assert.ok(html.includes('failed'))
  assert.ok(html.includes('missing'))
  assert.ok(!html.includes('<script>'))
})
