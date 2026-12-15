import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, test } from 'vitest'

import { RequestPluginAdminSteps } from '../request-plugin-record'

afterEach(cleanup)

test('admin details distinguish image skips, reuse and pre-upgrade records', () => {
  const image = {
    plugin: 'image-compress',
    stage: 'outbound',
    instance: 'bound',
  }
  render(
    <RequestPluginAdminSteps
      steps={[
        image,
        {
          ...image,
          image_compression: {
            body_bytes: 15728639,
            min_request_mib: 15,
            skipped: true,
          },
        },
        {
          ...image,
          effects: 8,
          image_compression: {
            body_bytes: 15728640,
            min_request_mib: 15,
            cache_hits: 4,
            duplicates: 2,
            coalesced: 1,
          },
        },
      ]}
    />
  )
  expect(screen.getByText('Skipped below 15 MiB')).toBeVisible()
  expect(screen.getByText('15,728,639 B')).toBeVisible()
  expect(screen.getByText('15,728,640 B')).toBeVisible()
  expect(
    screen.getByText('8 selected · 4 cached · 2 repeated · 1 shared')
  ).toBeVisible()
  expect(screen.getAllByText('Image compression')).toHaveLength(2)
})
