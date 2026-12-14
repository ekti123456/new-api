import assert from 'node:assert/strict'
import { after, test, type TestContext } from 'node:test'

import { Window } from 'happy-dom'

const domWindow = new Window()
for (const key of [
  'window',
  'document',
  'navigator',
  'HTMLElement',
  'HTMLInputElement',
  'SVGElement',
  'Node',
  'Element',
  'Event',
  'CustomEvent',
  'MutationObserver',
  'requestAnimationFrame',
  'cancelAnimationFrame',
  'getComputedStyle',
  'localStorage',
] as const) {
  Object.defineProperty(globalThis, key, {
    configurable: true,
    value: domWindow[key],
  })
}

const { act } = await import('react')
const { createRoot } = await import('react-dom/client')
const { QueryClient, QueryClientProvider } =
  await import('@tanstack/react-query')
const { createInstance } = await import('i18next')
const { I18nextProvider, initReactI18next } = await import('react-i18next')
const { api } = await import('@/lib/api')
const { SettingsPageProvider } =
  await import('../../components/settings-page-context')
const { RateLimitSection } = await import('../rate-limit-section')

const i18n = createInstance()
await i18n
  .use(initReactI18next)
  .init({ lng: 'en', resources: { en: { translation: {} } } })
;(
  globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT: boolean }
).IS_REACT_ACT_ENVIRONMENT = true
after(() => domWindow.close())

const defaultValues = {
  GlobalWebRateLimitEnabled: false,
  GlobalAPIRateLimitEnabled: false,
  CriticalRateLimitEnabled: false,
  ModelRequestRateLimitEnabled: false,
  ModelRPMRateLimitEnabled: false,
  ModelRequestConcurrencyLimitEnabled: true,
  DefaultUserConcurrencyLimit: 5,
  BackgroundUserConcurrencyLimit: 5,
  UserConcurrencyCooldownSeconds: 3,
  ModelRequestRateLimitDurationMinutes: 1,
  ModelRequestRateLimitCount: 0,
  ModelRequestRateLimitSuccessCount: 1000,
  ModelRequestRateLimitGroup: '{}',
  ModelRPMRateLimitModels: '{}',
}

async function renderRateLimits(
  testContext: TestContext,
  initialValues: typeof defaultValues
) {
  const container = document.createElement('div')
  const actions = document.createElement('div')
  document.body.append(container, actions)
  const root = createRoot(container)
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false, gcTime: Infinity },
      queries: { retry: false },
    },
  })
  const originalAdapter = api.defaults.adapter
  const updates: unknown[] = []
  api.defaults.adapter = async (config) => {
    assert.equal(config.method, 'put')
    assert.equal(config.url, '/api/option/')
    updates.push(JSON.parse(String(config.data)))
    return {
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { success: true },
    }
  }
  testContext.after(async () => {
    await act(async () => root.unmount())
    api.defaults.adapter = originalAdapter
    queryClient.clear()
    container.remove()
    actions.remove()
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={queryClient}>
        <I18nextProvider i18n={i18n}>
          <SettingsPageProvider actionsContainer={actions}>
            <RateLimitSection defaultValues={initialValues} />
          </SettingsPageProvider>
        </I18nextProvider>
      </QueryClientProvider>
    )
  )
  return { container, actions, updates }
}

test('background concurrency defaults to five, validates input and saves without changing main concurrency', async (testContext) => {
  const { container, actions, updates } = await renderRateLimits(
    testContext,
    defaultValues
  )
  const label = [...container.querySelectorAll('label')].find(
    (item) => item.textContent === 'Per-user background concurrency'
  )
  assert.ok(label)
  const input = container.querySelector<HTMLInputElement>(
    `[id="${label.htmlFor}"]`
  )
  assert.ok(input)
  assert.equal(input.value, '5')
  const save = [...actions.querySelectorAll('button')].find(
    (item) => item.textContent === 'Save rate limits'
  )
  assert.ok(save)
  const setter = Object.getOwnPropertyDescriptor(
    domWindow.HTMLInputElement.prototype,
    'value'
  )?.set
  assert.ok(setter)
  for (const value of ['', '0', '1.5', '100001']) {
    await act(async () => {
      setter.call(input, value)
      input.dispatchEvent(
        new domWindow.Event('input', { bubbles: true }) as unknown as Event
      )
    })
    await act(async () => save.click())
    assert.equal(input.getAttribute('aria-invalid'), 'true', value)
    assert.deepEqual(updates, [])
  }
  await act(async () => {
    setter.call(input, '7')
    input.dispatchEvent(
      new domWindow.Event('input', { bubbles: true }) as unknown as Event
    )
  })
  await act(async () => save.click())
  assert.equal(input.getAttribute('aria-invalid'), 'false')
  assert.deepEqual(updates, [
    { key: 'BackgroundUserConcurrencyLimit', value: 7 },
  ])
})

test('IP switches save independently without changing model or concurrency limits', async (testContext) => {
  const { container, actions, updates } = await renderRateLimits(testContext, {
    ...defaultValues,
    GlobalAPIRateLimitEnabled: true,
  })
  const toggle = (label: string) => {
    const control = container.querySelector<HTMLElement>(
      `[role="switch"][aria-label="${label}"]`
    )
    assert.ok(control, label)
    return control
  }
  const web = toggle('Web pages and static files')
  const dashboard = toggle('Dashboard API')
  const login = toggle('Login and sensitive operations')
  assert.equal(web.getAttribute('aria-checked'), 'false')
  assert.equal(dashboard.getAttribute('aria-checked'), 'true')
  assert.equal(login.getAttribute('aria-checked'), 'false')
  await act(async () => web.click())
  await act(async () => dashboard.click())
  assert.equal(login.getAttribute('aria-checked'), 'false')
  await act(async () => login.click())
  assert.deepEqual(updates, [])
  const save = [...actions.querySelectorAll('button')].find(
    (button) => button.textContent === 'Save rate limits'
  )
  assert.ok(save)
  await act(async () => save.click())
  assert.deepEqual(updates, [
    { key: 'GlobalWebRateLimitEnabled', value: true },
    { key: 'GlobalAPIRateLimitEnabled', value: false },
    { key: 'CriticalRateLimitEnabled', value: true },
  ])
})

for (const initiallyEnabled of [true, false]) {
  test(`concurrency toggle starting ${initiallyEnabled ? 'on' : 'off'} controls main and background settings without clearing saved limits`, async (testContext) => {
    const { container, actions, updates } = await renderRateLimits(
      testContext,
      {
        ...defaultValues,
        ModelRequestConcurrencyLimitEnabled: initiallyEnabled,
        BackgroundUserConcurrencyLimit: 7,
      }
    )
    const labels = [...container.querySelectorAll('label')]
    const inactiveNotice =
      'User concurrency limiting is off. Main and background limits are inactive; saved values are retained.'
    assert.equal(
      container.textContent?.includes(inactiveNotice),
      !initiallyEnabled
    )
    const controls = [
      ['Default user concurrency', '5'],
      ['Per-user background concurrency', '7'],
      ['Concurrency slot cooldown', '3'],
    ].map(([name, value]) => {
      const label = labels.find((item) => item.textContent === name)
      assert.ok(label)
      const input = container.querySelector<HTMLInputElement>(
        `input[id="${label.htmlFor}"], [id="${label.htmlFor}"] input`
      )
      assert.ok(input)
      assert.equal(input.disabled, !initiallyEnabled, name)
      assert.equal(input.value, value)
      return { input, value }
    })
    const toggle = labels.find(
      (item) => item.textContent === 'Enable user concurrency limiting'
    )
    assert.ok(toggle)
    await act(async () => toggle.click())
    assert.equal(
      container.textContent?.includes(inactiveNotice),
      initiallyEnabled
    )
    for (const { input, value } of controls) {
      assert.equal(input.disabled, initiallyEnabled)
      assert.equal(input.value, value)
    }
    const save = [...actions.querySelectorAll('button')].find(
      (item) => item.textContent === 'Save rate limits'
    )
    assert.ok(save)
    await act(async () => save.click())
    assert.deepEqual(updates, [
      { key: 'ModelRequestConcurrencyLimitEnabled', value: !initiallyEnabled },
    ])
    await act(async () => toggle.click())
    for (const { input, value } of controls) {
      assert.equal(input.disabled, !initiallyEnabled)
      assert.equal(input.value, value)
    }
  })
}
