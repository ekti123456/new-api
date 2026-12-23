import { act, renderHook } from '@testing-library/react'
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
import { useState } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { DEFAULT_CONFIG, DEFAULT_PARAMETER_ENABLED } from '../../constants'
import {
  createLoadingAssistantMessage,
  createUserMessage,
  getMessageContent,
  getMessageErrorState,
} from '../../lib'
import type { Message } from '../../types'
import { useChatHandler } from '../use-chat-handler'

vi.mock('@/lib/api', () => ({ getFreshAuthHeaders: async () => ({}) }))

// Leave sse.js, the Playground controller and React's batched message
// updates in place. Only the HTTP boundary supplies synthetic SSE bytes.
const connections: ChatConnection[] = []
function connection() {
  const current = connections.at(-1)
  if (!current) throw new Error('No active chat request')
  return current
}
class ChatConnection extends EventTarget {
  status = 200
  responseText = ''
  open(method: string, path: string) {
    expect([method, path]).toEqual(['POST', '/pg/chat/completions'])
  }
  setRequestHeader() {}
  send() {
    connections.push(this)
  }
  abort() {
    this.dispatchEvent(new Event('abort'))
  }
  receive(bytes: string) {
    this.responseText += bytes
    this.dispatchEvent(new Event('progress'))
  }
  eof() {
    this.dispatchEvent(new Event('load'))
  }
}

beforeEach(() => vi.stubGlobal('XMLHttpRequest', ChatConnection))
afterEach(() => {
  connections.length = 0
  vi.unstubAllGlobals()
})

async function startPlayground() {
  const { result } = renderHook(() => {
    const [messages, setMessages] = useState<Message[]>([])
    const { sendChat, isGenerating } = useChatHandler({
      config: { ...DEFAULT_CONFIG, model: 'gemini-4-neon', stream: true },
      parameterEnabled: DEFAULT_PARAMETER_ENABLED,
      onMessageUpdate: setMessages,
    })
    return {
      isGenerating,
      message: messages[0],
      send() {
        setMessages([createLoadingAssistantMessage()])
        sendChat([createUserMessage('hi')])
      },
    }
  })
  await act(async () => result.current.send())
  expect(result.current.isGenerating).toBe(true)
  return result
}

const answer = 'data: {"choices":[{"index":0,"delta":{"content":"OK"}}]}\n\n'
const stop =
  'data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}\n\n'
const receipt =
  'data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":1,"total_tokens":13}}\n\n'

it('keeps the response open through stop and usage, then completes on the actual split [DONE] and accepts the next turn', async () => {
  const result = await startPlayground()
  act(() => connection().receive(`${answer}${stop}${receipt}data: [DO`))
  expect(result.current.isGenerating).toBe(true)
  act(() => connection().receive('NE]\r\n\r\n'))
  expect(result.current.isGenerating).toBe(false)
  expect(result.current.message.status).toBe('complete')
  expect(getMessageContent(result.current.message)).toBe('OK')
  await act(async () => result.current.send())
  act(() => connection().receive(`${answer}${stop}data: [DONE]\n\n`))
  expect(result.current.isGenerating).toBe(false)
  expect(result.current.message.status).toBe('complete')
})

it('shows a data error after stop, preserves the answer, and never turns a later [DONE] into success', async () => {
  const result = await startPlayground()
  act(() =>
    connection().receive(
      `${answer}${stop}data: {"error":{"code":"bad_response","message":"upstream interrupted"}}\n\n`
    )
  )
  expect(result.current.isGenerating).toBe(false)
  act(() => connection().receive('data: [DONE]\n\n'))
  expect(result.current.message.status).toBe('error')
  expect(result.current.message?.errorCode).toBe('bad_response')
  expect(getMessageContent(result.current.message)).toBe('OK')
  expect(
    getMessageErrorState(result.current.message, false)?.content
  ).toContain('upstream interrupted')
})

it('reports transport EOF without a terminal marker instead of spinning or inventing completion', async () => {
  const result = await startPlayground()
  act(() => {
    connection().receive(answer + stop)
    connection().eof()
  })
  expect(result.current.isGenerating).toBe(false)
  expect(result.current.message.status).toBe('error')
  expect(getMessageContent(result.current.message)).toBe('OK')
})
