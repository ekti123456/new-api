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
import { useNavigate } from '@tanstack/react-router'
import { CheckIcon, CopyIcon } from 'lucide-react'
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { api } from '@/lib/api'
import { copyToClipboard } from '@/lib/copy-to-clipboard'

import { AuthLayout } from '../auth-layout'

export type ResetPasswordSearchParams = {
  email?: string
  token?: string
}

type ResetPasswordConfirmProps = ResetPasswordSearchParams

export function ResetPasswordConfirm({
  email,
  token,
}: ResetPasswordConfirmProps) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const [newPassword, setNewPassword] = useState('')
  const [loading, setLoading] = useState(false)
  const [copied, setCopied] = useState(false)
  const submitting = useRef(false)
  const [failure, setFailure] = useState('')
  const valid =
    typeof email === 'string' &&
    !!email.trim() &&
    typeof token === 'string' &&
    !!token.trim()
  const error = valid
    ? failure
    : t('Invalid reset link, please request a new password reset.')

  async function handleSubmit() {
    if (!valid || submitting.current || newPassword) return
    submitting.current = true
    setLoading(true)
    setFailure('')
    try {
      const { data } = await api.post<{
        success: boolean
        data?: string
        message?: string
      }>(
        '/api/user/reset',
        { email, token },
        {
          skipBusinessError: true,
          skipErrorHandler: true,
          skipAuthRefresh: true,
          timeout: 30000,
        }
      )
      if (
        data?.success !== true ||
        typeof data.data !== 'string' ||
        !data.data
      ) {
        setFailure(data?.message || t('Request failed'))
        return
      }
      const password = data.data
      setNewPassword(password)
      setCopied(await copyToClipboard(password).catch(() => false))
    } catch {
      setFailure(t('Request failed'))
    } finally {
      submitting.current = false
      setLoading(false)
    }
  }

  async function handleCopy() {
    if (!newPassword) return
    const success = await copyToClipboard(newPassword).catch(() => false)
    setCopied(success)
    if (success) toast.success(t('Password has been copied to clipboard'))
    else toast.error(t('Copy failed'))
  }

  return (
    <AuthLayout>
      <div className='w-full space-y-8'>
        <div className='space-y-2'>
          <h2 className='text-center text-2xl font-semibold tracking-tight sm:text-left'>
            {t('Reset password')}
          </h2>
          <p className='text-muted-foreground text-left text-sm sm:text-base'>
            {newPassword
              ? t('auth.resetPasswordConfirm.success')
              : t('auth.resetPasswordConfirm.description')}
          </p>
        </div>

        <div className='space-y-4'>
          {error && (
            <Alert variant='destructive'>
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}

          <div className='space-y-2'>
            <Label htmlFor='email'>{t('Email')}</Label>
            <Input
              id='email'
              type='email'
              value={typeof email === 'string' ? email : ''}
              disabled
              placeholder={t('Waiting for email...')}
            />
          </div>

          {newPassword && (
            <div className='space-y-2'>
              <Label htmlFor='password'>{t('New password')}</Label>
              <div className='flex gap-2'>
                <Input
                  id='password'
                  value={newPassword}
                  readOnly
                  className='font-mono'
                />
                <Button
                  type='button'
                  size='icon'
                  variant='outline'
                  aria-label={t('Copy')}
                  onClick={handleCopy}
                >
                  {copied ? (
                    <CheckIcon className='h-4 w-4' />
                  ) : (
                    <CopyIcon className='h-4 w-4' />
                  )}
                </Button>
              </div>
            </div>
          )}

          {error && (
            <Button
              type='button'
              className='w-full'
              onClick={() =>
                navigate({ to: '/forgot-password', replace: true })
              }
            >
              {t('Request a new reset link')}
            </Button>
          )}
          {!error && !newPassword && (
            <Button
              type='button'
              className='w-full'
              onClick={handleSubmit}
              disabled={loading}
            >
              {loading
                ? t('Processing...')
                : t('auth.resetPasswordConfirm.confirm')}
            </Button>
          )}
          {newPassword && (
            <Button
              type='button'
              className='w-full'
              onClick={() => navigate({ to: '/sign-in', replace: true })}
            >
              {t('auth.resetPasswordConfirm.backToLogin')}
            </Button>
          )}
          {!newPassword && (
            <Button
              variant='link'
              className='w-full'
              onClick={() => navigate({ to: '/sign-in', replace: true })}
            >
              {t('Back to login')}
            </Button>
          )}
        </div>
      </div>
    </AuthLayout>
  )
}
