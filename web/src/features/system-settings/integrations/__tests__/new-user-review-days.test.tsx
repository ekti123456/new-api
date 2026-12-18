import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it } from 'vitest'

import { api } from '@/lib/api'

import type { AuditEditor } from '../codex-audit-api'
import { CodexAuditSettingsSection } from '../codex-audit-settings-section'

const adapter = api.defaults.adapter

async function renderSettings(days: number) {
  const editor: AuditEditor = {
    revision: 'first',
    source: 'database',
    cpa_supported: false,
    connections: [],
    settings: {
      enabled: false,
      identity_forward_enabled: false,
      audit_enabled: true,
      strike_enabled: false,
      account_ban_enabled: false,
      ip_block_enabled: false,
      ban_after: 2,
      window_seconds: 86400,
      new_user_review_days: days,
      cpa_instance_id: '',
    },
  }
  const writes: AuditEditor[] = []
  api.defaults.adapter = async (config) => {
    let data = editor
    if (config.method === 'put') {
      data = JSON.parse(config.data as string) as AuditEditor
      writes.push(data)
    }
    return {
      data: { success: true, data },
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
    }
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <CodexAuditSettingsSection />
    </QueryClientProvider>
  )
  const input = await screen.findByRole('spinbutton', {
    name: 'New user review days (0 = off)',
  })
  return {
    input,
    writes,
    save: screen.getByRole('button', { name: 'Save Changes' }),
  }
}

describe('New user review days', () => {
  afterEach(() => {
    api.defaults.adapter = adapter
  })
  it.each([0, 14])(
    'saves %i days independently from the violation window',
    async (days) => {
      const user = userEvent.setup()
      const { input, writes, save } = await renderSettings(7)
      expect(input).toHaveValue(7)
      await user.clear(input)
      await user.type(input, String(days))
      expect(writes).toHaveLength(0)
      await user.click(save)
      await waitFor(() => expect(writes).toHaveLength(1))
      expect(writes[0].settings).toMatchObject({
        new_user_review_days: days,
        window_seconds: 86400,
        strike_enabled: false,
      })
      expect(input).toHaveValue(days)
    }
  )
  it('renders a saved zero and refuses invalid durations', async () => {
    const user = userEvent.setup()
    const { input, writes, save } = await renderSettings(0)
    expect(input).toHaveValue(0)
    for (const value of ['-1', '1.5', '']) {
      await user.clear(input)
      if (value) await user.type(input, value)
      await user.click(save)
      expect(writes).toHaveLength(0)
    }
  })
})
