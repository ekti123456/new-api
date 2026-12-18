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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { RotateCcw } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { isUserDeleted } from '../constants'
import type { User } from '../types'

type ReviewField = 'cyb_request_filter' | 'cyb_codex_review'

type ReviewChange = { field: ReviewField } & (
  | { enabled: boolean }
  | { reset: true }
)

export function CYBReviewCell(props: { user: User }) {
  const { t } = useTranslation()
  const user = props.user
  const root = useAuthStore((s) => s.auth.user?.role === 100)
  const client = useQueryClient()
  const mutation = useMutation({
    mutationFn: async (change: ReviewChange) => {
      const result = await api.put(`/api/user/${user.id}/cyb-review`, change)
      if (!result.data.success) throw new Error(result.data.message)
    },
    onSuccess: () => client.invalidateQueries({ queryKey: ['users'] }),
    onError: () => toast.error(t('Unable to update CYB review')),
  })
  const canEdit = root && user.role < 10 && !isUserDeleted(user)
  const days = user.new_user_review_days_left ?? 0
  let heading = ''
  if (user.first_cyb_at) {
    heading = `${t('First CYB')} · ${new Date(user.first_cyb_at * 1000).toLocaleString()}`
  } else if (days > 0) {
    heading = t('New user · {{days}}d left', { days })
  }
  return (
    <div className='grid gap-1'>
      {heading && (
        <span className='text-muted-foreground text-xs'>{heading}</span>
      )}
      {(['cyb_request_filter', 'cyb_codex_review'] as const).map((field) => {
        const label =
          field === 'cyb_request_filter'
            ? t('NewAPI request filter')
            : t('Codex2 enhanced review')
        const resetLabel = t('Restore automatic setting for {{name}}', {
          name: label,
        })
        return (
          <div key={field} className='flex items-center gap-1'>
            <label className='flex items-center gap-2'>
              <Switch
                size='sm'
                checked={!!user[field]}
                disabled={!canEdit || mutation.isPending}
                onCheckedChange={(enabled) =>
                  mutation.mutate({ field, enabled })
                }
              />
              {label}
            </label>
            {canEdit && user[`${field}_manual`] && (
              <button
                type='button'
                className='text-muted-foreground hover:text-foreground inline-flex size-5 shrink-0 items-center justify-center rounded-sm focus-visible:ring-2'
                title={resetLabel}
                aria-label={resetLabel}
                disabled={mutation.isPending}
                onClick={() => mutation.mutate({ field, reset: true })}
              >
                <RotateCcw aria-hidden='true' className='size-3.5' />
              </button>
            )}
          </div>
        )
      })}
    </div>
  )
}
