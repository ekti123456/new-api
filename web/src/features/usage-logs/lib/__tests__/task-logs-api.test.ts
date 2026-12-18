import { expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { getAllTaskLogs, getUserTaskLogs } from '../../api'

it('requests the registered task list URLs and keeps the ID filter for each scope', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: { items: [] } } })
  for (const [load, path] of [
    [getAllTaskLogs, '/api/task/'],
    [getUserTaskLogs, '/api/task/self'],
  ] as const) {
    await load({ p: 2, page_size: 10, task_id: 'job#9' })
    const url = new URL(
      get.mock.calls.at(-1)?.[0] ?? '',
      'https://dashboard.example'
    )
    expect(url.pathname).toBe(path)
    expect(url.searchParams.get('task_id')).toBe('job#9')
    expect(url.searchParams.get('p')).toBe('2')
  }
})
