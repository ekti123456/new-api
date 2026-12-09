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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useFormContext, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import {
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Textarea } from '@/components/ui/textarea'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { useAuthStore } from '@/stores/auth-store'

import { getTaskPluginOptions } from '../api'
import { channelsQueryKeys } from '../lib'
import type { ChannelFormValues } from '../lib/channel-form'
import { PluginLoginDialog } from './dialogs/plugin-login-dialog'
import { ChannelRequestPluginsField } from './drawers/channel-request-plugins-field'
import { PluginCredentialPanel } from './drawers/plugin-credential-panel'

type Props = {
  channelType: number
  channelId: number | null
  disabled: boolean
  multiKey: boolean
}
export function ChannelPluginSettings(props: Props) {
  const { t } = useTranslation()
  const user = useAuthStore((s) => s.auth.user)
  const canBind = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.TASK_PLUGIN,
    ADMIN_PERMISSION_ACTIONS.BIND
  )
  const form = useFormContext<ChannelFormValues>()
  const key = useWatch({ control: form.control, name: 'task_plugin_key' })
  const options = useQuery({
    queryKey: ['task-plugin-options'],
    queryFn: getTaskPluginOptions,
    enabled: canBind && (props.channelType === 61 || props.channelType === 60),
  })
  const plugin = options.data?.find((item) => item.key === key)
  const [login, setLogin] = useState<{
    index: number | null
    add?: boolean
  } | null>(null)
  const client = useQueryClient()
  if (!canBind) return null
  return (
    <div className='space-y-4 px-4 py-3'>
      {props.channelType === 61 && (
        <>
          <FormField
            control={form.control}
            name='task_plugin_key'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Plugin')}</FormLabel>
                <FormControl>
                  <select
                    className='bg-background rounded-md border p-2'
                    {...field}
                    value={field.value ?? ''}
                    disabled={props.disabled}
                  >
                    <option value=''>{t('Select a plugin')}</option>
                    {key && !plugin && <option value={key}>{key}</option>}
                    {options.data?.map((item) => (
                      <option value={item.key} key={item.key}>
                        {item.name} ({item.key})
                      </option>
                    ))}
                  </select>
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          {plugin?.channelConfig && (
            <FormField
              control={form.control}
              name='plugin_config_text'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Plugin configuration (JSON)')}</FormLabel>
                  <FormControl>
                    <Textarea
                      {...field}
                      value={field.value ?? '{}'}
                      disabled={props.disabled}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          )}
          {Boolean(plugin?.relayRoutes?.length) && (
            <FormField
              control={form.control}
              name='plugin_routes'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Routes')}</FormLabel>
                  {plugin?.relayRoutes?.map((route) => (
                    <label key={route.key} className='flex items-center gap-2'>
                      <input
                        type='checkbox'
                        disabled={props.disabled}
                        checked={
                          field.value?.[route.key] ?? route.default_enabled
                        }
                        onChange={(event) =>
                          field.onChange({
                            ...field.value,
                            [route.key]: event.target.checked,
                          })
                        }
                      />
                      {route.incoming_path} → {route.upstream_path}
                    </label>
                  ))}
                </FormItem>
              )}
            />
          )}
          {plugin?.login && (
            <PluginCredentialPanel
              channelId={props.channelId}
              multiKey={props.multiKey}
              disabled={props.disabled}
              onLogin={(index, add) => setLogin({ index, add })}
            />
          )}
          {plugin && props.channelId && login && (
            <PluginLoginDialog
              open
              channelId={props.channelId}
              plugin={plugin}
              keyIndex={login.index}
              add={login.add}
              onOpenChange={(open) => {
                if (!open) setLogin(null)
              }}
              onDone={() => {
                if (props.channelId === null) return
                void client.invalidateQueries({
                  queryKey: channelsQueryKeys.pluginCredentials(
                    props.channelId
                  ),
                })
              }}
            />
          )}
        </>
      )}
      {props.channelType === 60 && (
        <FormField
          control={form.control}
          name='task_extend_plugin_keys'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Task plugins')}</FormLabel>
              <FormControl>
                <select
                  multiple
                  className='bg-background rounded-md border p-2'
                  disabled={props.disabled}
                  value={field.value ?? []}
                  onChange={(event) =>
                    field.onChange(
                      Array.from(
                        event.target.selectedOptions,
                        (option) => option.value
                      )
                    )
                  }
                >
                  {[
                    ...new Set([
                      ...(field.value ?? []),
                      ...(options.data ?? [])
                        .filter((item) => item.upstreams?.includes('new_api'))
                        .map((item) => item.key),
                    ]),
                  ].map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
      )}
      <FormField
        control={form.control}
        name='request_plugins'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('Request processing')}</FormLabel>
            <FormControl>
              <ChannelRequestPluginsField
                disabled={props.disabled}
                value={field.value ?? []}
                onChange={field.onChange}
              />
            </FormControl>
          </FormItem>
        )}
      />
    </div>
  )
}
