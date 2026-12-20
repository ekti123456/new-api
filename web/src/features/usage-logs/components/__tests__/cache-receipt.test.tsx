import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'

import type { LogOtherData } from '../../types'
import { CacheReceipt } from '../cache-receipt'

const other: LogOtherData = {
  cache_usage_per_call: true,
  admin_info: {
    ws_round: {
      request_id: 'rid2',
      handshake_request_id: 'rid0',
      turn: 3,
      attempt: 2,
      link: 'signed_round',
    },
    internal_search_usage: {
      input_tokens: 20,
      cached_tokens: 0,
      output_tokens: 3,
    },
  },
}

it('does not expose internal counters or connection IDs to non-admins', () => {
  const { container } = render(<CacheReceipt isAdmin={false} other={other} />)
  expect(container).toBeEmptyDOMElement()
})

it('shows zero, signed turn and attempt as distinct diagnostic values', () => {
  const { container } = render(<CacheReceipt isAdmin other={other} />)
  expect(screen.getByText('Internal search usage')).toBeInTheDocument()
  expect(screen.getByText('0')).toBeInTheDocument()
  expect(container).toHaveTextContent('rid0')
  expect(container).toHaveTextContent('3')
  expect(container).toHaveTextContent('2')
  expect(container).not.toHaveTextContent('Unknown')
})

it('an unreported tool usage has no made-up zero', () => {
  render(<CacheReceipt isAdmin other={{ cache_usage_per_call: true }} />)
  expect(screen.getByText('Unknown')).toBeInTheDocument()
})

it('labels handshake-only evidence and does not invent a verified round', () => {
  render(
    <CacheReceipt
      isAdmin
      other={{
        admin_info: {
          ws_round: {
            request_id: 'abc',
            handshake_request_id: 'old',
            turn: 1,
            attempt: 1,
            link: 'signed_handshake',
          },
        },
      }}
    />
  )
  expect(screen.getByText('Handshake only')).toBeInTheDocument()
})

it('can copy the full handshake ID from a compact label', async () => {
  const id = '202612191901120000000001234567A3B5C6D7-ws-0'
  const spy = vi
    .spyOn(await import('@/lib/copy-to-clipboard'), 'copyToClipboard')
    .mockResolvedValue(true)
  const { container } = render(
    <CacheReceipt
      isAdmin
      other={{
        admin_info: {
          ws_round: {
            request_id: 'different',
            handshake_request_id: id,
            turn: 2,
            attempt: 1,
            link: 'signed_round',
          },
        },
      }}
    />
  )
  expect(container).not.toHaveTextContent(id)
  expect(screen.getByTitle(id)).toHaveTextContent('202612…6D7-ws-0')
  fireEvent.click(screen.getByRole('button', { name: 'Copy to clipboard' }))
  expect(spy).toHaveBeenCalledWith(id)
  expect(
    await screen.findByRole('button', { name: 'Copied' })
  ).toBeInTheDocument()
})
