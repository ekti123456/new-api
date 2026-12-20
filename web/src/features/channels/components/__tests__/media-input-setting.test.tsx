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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useForm } from 'react-hook-form'
import { describe, expect, test } from 'vitest'

import { Form } from '@/components/ui/form'

import {
  CHANNEL_FORM_DEFAULT_VALUES,
  channelFormSchema,
  transformChannelToFormDefaults,
  transformFormDataToCreatePayload,
  transformFormDataToUpdatePayload,
  type ChannelFormValues,
} from '../../lib/channel-form'
import { channelSchema } from '../../types'
import { MediaInputSetting } from '../media-input-setting'

function channel(id: number, type: number, setting?: string) {
  return channelSchema.parse({
    id,
    type,
    key: 'local',
    name: 'Test',
    models: 'model',
    status: 1,
    created_time: 0,
    test_time: 0,
    response_time: 0,
    balance_updated_time: 0,
    setting,
  })
}

function Editor(props: {
  defaults: ChannelFormValues
  disabled?: boolean
  onSave: (value: ChannelFormValues) => void
}) {
  const form = useForm<ChannelFormValues>({ defaultValues: props.defaults })
  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(props.onSave)}>
        <MediaInputSetting disabled={props.disabled} />
        <button type='submit'>Save</button>
      </form>
    </Form>
  )
}

const name = 'Disable audio and video input'

describe('Channel audio and video input', () => {
  test('new and existing channels allow input until individually disabled', () => {
    expect(CHANNEL_FORM_DEFAULT_VALUES.disable_audio_video_input).toBe(false)
    const legacy = transformChannelToFormDefaults(channel(1, 1))
    expect(legacy.disable_audio_video_input).toBe(false)
    const created = transformFormDataToCreatePayload(
      channelFormSchema.parse({ ...legacy, disable_audio_video_input: true })
    ).channel
    expect(
      transformChannelToFormDefaults(channel(2, 1, created.setting ?? ''))
        .disable_audio_video_input
    ).toBe(true)
    expect(legacy.disable_audio_video_input).toBe(false)
  })

  test.each([1, 14, 24, 60])(
    'channel type %i toggles independently of passthrough',
    async (type) => {
      const user = userEvent.setup()
      const row = channel(12, type, '{"pass_through_body_enabled":true}')
      const saved: ChannelFormValues[] = []
      render(
        <Editor
          defaults={transformChannelToFormDefaults(row)}
          onSave={(values) => saved.push(values)}
        />
      )
      const toggle = screen.getByRole('switch', { name })
      const save = screen.getByRole('button', { name: 'Save' })
      expect(toggle).not.toBeChecked()
      await user.click(toggle)
      await user.click(save)
      toggle.focus()
      await user.keyboard(' ')
      await user.click(save)
      const updates = saved.map((values) => {
        const next = transformFormDataToUpdatePayload(values, row.id)
        return transformChannelToFormDefaults({ ...row, ...next })
      })
      expect(updates.map((v) => v.disable_audio_video_input)).toEqual([
        true,
        false,
      ])
      expect(updates.every((v) => v.pass_through_body_enabled)).toBe(true)
    }
  )

  test('a locked channel keeps its existing policy', async () => {
    const user = userEvent.setup()
    const row = channel(8, 1, '{"disable_audio_video_input":true}')
    render(
      <Editor
        defaults={transformChannelToFormDefaults(row)}
        disabled
        onSave={() => {}}
      />
    )
    const toggle = screen.getByRole('switch', { name })
    expect(toggle).toHaveAttribute('aria-disabled', 'true')
    await user.click(toggle)
    expect(toggle).toBeChecked()
  })
})
