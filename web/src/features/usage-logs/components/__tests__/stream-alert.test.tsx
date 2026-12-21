import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { StreamTpsCell } from '../timing-metrics-cell'

it('shows a late receipt separately from successful delivery and never opens the row on tap', async () => {
  const row = vi.fn()
  const user = userEvent.setup()
  render(
    <div onClick={row}>
      <StreamTpsCell
        isStream
        tokensPerSecond={36}
        streamStatus={{
          status: 'error',
          end_reason: 'client_gone',
          delivery: {
            terminal_event: 'response.completed',
            terminal_write: 'skipped',
            usage_source: 'upstream',
            usage_after_cancel: true,
            client_canceled_at_unix_ms: 1000,
            terminal_received_at_unix_ms: 3056,
          },
        }}
      />
    </div>
  )
  const item = screen.getByRole('button', { name: /Downstream disconnected/ })
  expect(item).toHaveAttribute('aria-expanded', 'false')
  expect(screen.getByText('36 t/s')).toBeInTheDocument()
  fireEvent.click(item)
  expect(row).not.toHaveBeenCalled()
  expect(await screen.findByRole('dialog')).toHaveTextContent(
    'Final usage arrived after disconnect'
  )
  expect(screen.getByRole('dialog')).toHaveTextContent('2.06 s')
  expect(item).toHaveAttribute('aria-expanded', 'true')
  await user.keyboard('{Escape}')
  await waitFor(() => expect(item).toHaveAttribute('aria-expanded', 'false'))
})

it('keyboard users can check that a disconnected request awaits usage review', async () => {
  const user = userEvent.setup()
  render(
    <StreamTpsCell
      isStream
      usagePending
      streamStatus={{
        status: 'error',
        end_reason: 'client_gone',
        delivery: { usage_source: 'missing' },
      }}
    />
  )
  await user.tab()
  expect(
    screen.getByRole('button', { name: /Downstream disconnected/ })
  ).toHaveFocus()
  await user.keyboard('{Enter}')
  const dialog = await screen.findByRole('dialog')
  expect(dialog).toHaveTextContent('Pending review')
  expect(dialog).not.toHaveTextContent('Final usage arrived after disconnect')
})

it('identifies an unexecuted subagent task even when its zero usage was delivered', async () => {
  render(
    <StreamTpsCell
      isStream
      streamStatus={{
        status: 'error',
        end_reason: 'done',
        delivery: {
          terminal_event: 'response.incomplete',
          response_status: 'incomplete',
          incomplete_reason: 'agent_task_unavailable',
          terminal_write: 'flushed',
          usage_source: 'upstream',
        },
      }}
    />
  )
  const button = screen.getByRole('button', {
    name: 'Subagent task not executed',
  })
  await userEvent.setup().click(button)
  expect(await screen.findByRole('dialog')).toHaveTextContent(
    'Subagent task not executed'
  )
})

it.each([
  ['done', 'response.failed', 'Upstream failed'],
  ['done', 'error', 'Upstream failed'],
  ['scanner_error', '', 'Upstream read failed'],
  ['timeout', '', 'Stream timeout'],
  ['eof', '', 'Missing final event'],
] as const)(
  'identifies %s / %s without exposing diagnostic messages',
  async (reason, event, label) => {
    render(
      <StreamTpsCell
        isStream
        streamStatus={{
          status: 'error',
          end_reason: reason,
          end_error: 'private error',
          delivery: { terminal_event: event },
        }}
      />
    )
    const button = screen.getByRole('button', { name: label })
    await userEvent.setup().hover(button)
    expect(await screen.findByRole('dialog')).toHaveTextContent(label)
    expect(screen.queryByText(/private error/)).not.toBeInTheDocument()
  }
)

it('leaves healthy streams, non-stream requests and unknown historical status alone', () => {
  const { rerender } = render(
    <StreamTpsCell
      isStream
      streamStatus={{
        status: 'ok',
        end_reason: 'done',
        delivery: {
          terminal_write: 'flushed',
          terminal_event: 'response.completed',
          client_canceled_at_unix_ms: 500,
        },
      }}
    />
  )
  expect(screen.queryByRole('button')).toBeNull()
  rerender(
    <StreamTpsCell
      isStream={false}
      streamStatus={{ status: 'error' }}
      usagePending
    />
  )
  expect(screen.queryByRole('button')).toBeNull()
  rerender(<StreamTpsCell isStream streamStatus={{}} />)
  expect(screen.queryByRole('button')).toBeNull()
})

it('never treats a write failure as a completed delivery even for old logs', () => {
  render(
    <StreamTpsCell
      isStream
      streamStatus={{
        status: 'ok',
        end_reason: 'done',
        delivery: {
          terminal_write: 'failed',
          terminal_event: 'response.completed',
          usage_source: 'upstream',
        },
      }}
    />
  )
  expect(
    screen.getByRole('button', { name: 'Downstream write failed' })
  ).toBeInTheDocument()
})
