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
import { zodResolver } from '@hookform/resolvers/zod'
import { Code2, Palette } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { JsonCodeEditor } from '@/components/json-code-editor'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'

import {
  SettingsControlGroup,
  SettingsForm,
  SettingsSwitchContent,
  SettingsSwitchField,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useUpdateOption } from '../hooks/use-update-option'
import { ModelRPMLimitEditor } from './model-rpm-limit-editor'
import { RateLimitVisualEditor } from './rate-limit-visual-editor'

const isValidJSON = (value: string | undefined) => {
  if (!value || value.trim() === '') return true
  try {
    const parsed = JSON.parse(value)
    if (typeof parsed !== 'object' || Array.isArray(parsed)) {
      return false
    }
    for (const [, val] of Object.entries(parsed)) {
      if (!Array.isArray(val) || val.length !== 2) return false
      if (typeof val[0] !== 'number' || typeof val[1] !== 'number') return false
      if (val[0] < 0 || val[1] < 1) return false
      if (val[0] > 2147483647 || val[1] > 2147483647) return false
    }
    return true
  } catch {
    return false
  }
}

const createRateLimitSchema = (t: (key: string) => string) =>
  z.object({
    GlobalWebRateLimitEnabled: z.boolean(),
    GlobalAPIRateLimitEnabled: z.boolean(),
    CriticalRateLimitEnabled: z.boolean(),
    ModelRequestRateLimitEnabled: z.boolean(),
    ModelRPMRateLimitEnabled: z.boolean(),
    ModelRequestConcurrencyLimitEnabled: z.boolean(),
    DefaultUserConcurrencyLimit: z.number().int().min(1).max(100000),
    BackgroundUserConcurrencyLimit: z.number().int().min(1).max(100000),
    UserConcurrencyCooldownSeconds: z.number().int().min(0).max(60),
    ModelRequestRateLimitDurationMinutes: z.number().min(0),
    ModelRequestRateLimitCount: z.number().min(0).max(100000000),
    ModelRequestRateLimitSuccessCount: z.number().min(1).max(100000000),
    ModelRequestRateLimitGroup: z
      .string()
      .optional()
      .refine(isValidJSON, {
        message: t('Invalid JSON format or values out of allowed range'),
      }),
    ModelRPMRateLimitModels: z
      .string()
      .optional()
      .refine((value) => {
        if (!value || value.trim() === '') return true
        try {
          const parsed = JSON.parse(value) as unknown
          if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
            return false
          }
          return Object.entries(parsed).every(([modelName, rpm]) => {
            return (
              modelName.trim() !== '' &&
              typeof rpm === 'number' &&
              Number.isInteger(rpm) &&
              rpm >= 1 &&
              rpm <= 2147483647
            )
          })
        } catch {
          return false
        }
      }, t('Each model must have an integer RPM limit of at least 1')),
  })

type RateLimitFormValues = z.infer<ReturnType<typeof createRateLimitSchema>>

type RateLimitSectionProps = {
  defaultValues: RateLimitFormValues
}

export function RateLimitSection({ defaultValues }: RateLimitSectionProps) {
  const { t } = useTranslation()
  const updateOption = useUpdateOption()
  const [useVisualEditor, setUseVisualEditor] = useState(true)

  const ipLimits = [
    {
      name: 'GlobalWebRateLimitEnabled',
      label: t('Web pages and static files'),
      description: t('Limit page loads and requests for static files per IP.'),
    },
    {
      name: 'GlobalAPIRateLimitEnabled',
      label: t('Dashboard API'),
      description: t(
        'Limit dashboard and /api requests per IP, including sensitive operations.'
      ),
    },
    {
      name: 'CriticalRateLimitEnabled',
      label: t('Login and sensitive operations'),
      description: t(
        'Login, registration, session refresh, password reset, usage checks and payments share an additional IP limit. Turning it off removes this protection.'
      ),
    },
  ] as const

  const rateLimitSchema = createRateLimitSchema(t)

  const form = useForm<RateLimitFormValues>({
    resolver: zodResolver(rateLimitSchema),
    mode: 'onChange', // Enable real-time validation
    defaultValues,
  })
  const concurrencyEnabled = form.watch('ModelRequestConcurrencyLimitEnabled')

  useEffect(() => {
    form.reset(defaultValues)
  }, [defaultValues, form])

  const onSubmit = async (values: RateLimitFormValues) => {
    const updates = Object.entries(values).filter(
      ([key, value]) =>
        value !== defaultValues[key as keyof RateLimitFormValues]
    )

    for (const [key, value] of updates) {
      await updateOption.mutateAsync({ key, value: value ?? '' })
    }
  }

  return (
    <SettingsSection title={t('Rate Limiting')}>
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)}>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={updateOption.isPending}
            saveLabel='Save rate limits'
          />
          <SettingsControlGroup>
            <h3 className='text-sm font-semibold'>{t('IP rate limits')}</h3>
            <p className='text-muted-foreground text-xs'>
              {t(
                'Clients sharing an IP share each enabled limit. Requests over the limit return HTTP 429.'
              )}
            </p>
            <div className='divide-y'>
              {ipLimits.map((limit) => (
                <FormField
                  key={limit.name}
                  control={form.control}
                  name={limit.name}
                  render={({ field }) => (
                    <SettingsSwitchField
                      label={limit.label}
                      description={limit.description}
                      checked={field.value}
                      onCheckedChange={field.onChange}
                    />
                  )}
                />
              ))}
            </div>
          </SettingsControlGroup>
          <FormField
            control={form.control}
            name='ModelRequestRateLimitEnabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Enable model request rate limiting')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      'Model, user and token limits can still return HTTP 429 when IP rate limits are off.'
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='ModelRPMRateLimitEnabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Enable specified-model RPM limits')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      'Only configured models are limited. Limits are counted independently per user and model.'
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='ModelRPMRateLimitModels'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Specified-model RPM limits')}</FormLabel>
                <FormDescription>
                  {t(
                    'The RPM window is 60 seconds. Requests rejected by this rule do not affect other models.'
                  )}
                </FormDescription>
                <FormControl>
                  <ModelRPMLimitEditor
                    value={field.value || ''}
                    onChange={field.onChange}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='ModelRequestConcurrencyLimitEnabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>{t('Enable user concurrency limiting')}</FormLabel>
                  <FormDescription>
                    {t(
                      'Limit active model requests per user. Streaming and WebSocket requests keep a slot until the connection ends.'
                    )}
                    {!concurrencyEnabled && (
                      <span className='mt-1 block'>
                        {t(
                          'User concurrency limiting is off. Main and background limits are inactive; saved values are retained.'
                        )}
                      </span>
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='DefaultUserConcurrencyLimit'
            render={({ field }) => (
              <FormItem className='max-w-sm'>
                <FormLabel>{t('Default user concurrency')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    min={1}
                    max={100000}
                    step={1}
                    {...field}
                    disabled={!concurrencyEnabled}
                    onChange={(e) =>
                      field.onChange(Number.parseInt(e.target.value) || 1)
                    }
                  />
                </FormControl>
                <FormDescription>
                  {t('Used by users that inherit the system default')}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='BackgroundUserConcurrencyLimit'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Per-user background concurrency')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    min={1}
                    max={100000}
                    step={1}
                    className='max-w-sm'
                    {...field}
                    disabled={!concurrencyEnabled}
                    value={Number.isFinite(field.value) ? field.value : ''}
                    onChange={(event) =>
                      field.onChange(event.target.valueAsNumber)
                    }
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Background requests share a separate per-user pool across models and conversations. Waiting and execution both count; main-request slots are unaffected.'
                  )}{' '}
                  {t(
                    'Applies only when user concurrency limiting is enabled and the user has a positive concurrency limit.'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='UserConcurrencyCooldownSeconds'
            render={({ field }) => (
              <FormItem className='max-w-sm'>
                <FormLabel>{t('Concurrency slot cooldown')}</FormLabel>
                <FormControl>
                  <div className='flex items-center gap-2'>
                    <Input
                      type='number'
                      min={0}
                      max={60}
                      step={1}
                      {...field}
                      disabled={!concurrencyEnabled}
                      onChange={(e) =>
                        field.onChange(Number.parseInt(e.target.value) || 0)
                      }
                    />
                    <span className='text-muted-foreground text-sm'>
                      {t('seconds')}
                    </span>
                  </div>
                </FormControl>
                <FormDescription>
                  {t(
                    'Keep the slot occupied after a request finishes without delaying its response. Set to 0 to release immediately.'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <div className='grid gap-4 md:grid-cols-3'>
            <FormField
              control={form.control}
              name='ModelRequestRateLimitDurationMinutes'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Limit period')}</FormLabel>
                  <FormControl>
                    <div className='flex items-center gap-2'>
                      <Input
                        type='number'
                        min={0}
                        step={1}
                        {...field}
                        onChange={(e) =>
                          field.onChange(Number.parseInt(e.target.value) || 0)
                        }
                      />
                      <span className='text-muted-foreground text-sm'>
                        {t('minutes')}
                      </span>
                    </div>
                  </FormControl>
                  <FormDescription>
                    {t('Time window for rate limiting')}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />

            <FormField
              control={form.control}
              name='ModelRequestRateLimitCount'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Max requests per period')}</FormLabel>
                  <FormControl>
                    <div className='flex items-center gap-2'>
                      <Input
                        type='number'
                        min={0}
                        max={100000000}
                        step={1}
                        {...field}
                        onChange={(e) =>
                          field.onChange(Number.parseInt(e.target.value) || 0)
                        }
                      />
                      <span className='text-muted-foreground text-sm'>
                        {t('times')}
                      </span>
                    </div>
                  </FormControl>
                  <FormDescription>
                    {t('Including failed requests, 0 = unlimited')}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />

            <FormField
              control={form.control}
              name='ModelRequestRateLimitSuccessCount'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Max successful requests')}</FormLabel>
                  <FormControl>
                    <div className='flex items-center gap-2'>
                      <Input
                        type='number'
                        min={1}
                        max={100000000}
                        step={1}
                        {...field}
                        onChange={(e) =>
                          field.onChange(Number.parseInt(e.target.value) || 1)
                        }
                      />
                      <span className='text-muted-foreground text-sm'>
                        {t('times')}
                      </span>
                    </div>
                  </FormControl>
                  <FormDescription>
                    {t('Only successful requests')}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>

          <FormField
            control={form.control}
            name='ModelRequestRateLimitGroup'
            render={({ field }) => (
              <FormItem>
                <div className='flex items-center justify-between'>
                  <FormLabel>{t('Group-based rate limits')}</FormLabel>
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    onClick={() => setUseVisualEditor(!useVisualEditor)}
                  >
                    {useVisualEditor ? (
                      <>
                        <Code2 className='mr-2 h-4 w-4' />
                        {t('JSON Mode')}
                      </>
                    ) : (
                      <>
                        <Palette className='mr-2 h-4 w-4' />
                        {t('Visual Mode')}
                      </>
                    )}
                  </Button>
                </div>
                <FormControl>
                  {useVisualEditor ? (
                    <RateLimitVisualEditor
                      value={field.value || ''}
                      onChange={field.onChange}
                    />
                  ) : (
                    <JsonCodeEditor
                      value={field.value || ''}
                      onChange={field.onChange}
                      name={field.name}
                      onBlur={field.onBlur}
                      textareaRef={field.ref}
                      placeholder={`{\n  "default": [200, 100],\n  "vip": [0, 1000]\n}`}
                      aria-invalid={Boolean(
                        form.formState.errors.ModelRequestRateLimitGroup
                      )}
                    />
                  )}
                </FormControl>
                {!useVisualEditor && (
                  <FormDescription>
                    <div className='space-y-1 text-xs'>
                      <p className='font-semibold'>{t('Format:')}</p>
                      <ul className='list-inside list-disc space-y-0.5 pl-2'>
                        <li>
                          {t('JSON object:')}{' '}
                          {`{"groupName": [maxRequests, maxSuccess]}`}
                        </li>
                        <li>
                          {t('Example:')}{' '}
                          {`{"default": [200, 100], "vip": [0, 1000]}`}
                        </li>
                        <li>
                          {t(
                            'maxRequests ≥ 0, maxSuccess ≥ 1, both ≤ 2,147,483,647'
                          )}
                        </li>
                        <li>
                          {t(
                            'Group config overrides global limits, shares the same period'
                          )}
                        </li>
                      </ul>
                    </div>
                  </FormDescription>
                )}
                <FormMessage />
              </FormItem>
            )}
          />
        </SettingsForm>
      </Form>
    </SettingsSection>
  )
}
