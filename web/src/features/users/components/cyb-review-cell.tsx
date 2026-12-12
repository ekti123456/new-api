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
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/api'
import { useAuthStore } from '@/stores/auth-store'

import { isUserDeleted } from '../constants'
import type { User } from '../types'

type ReviewField = 'cyb_request_filter' | 'cyb_codex_review'

export function CYBReviewCell({ user }: { user: User }) {
  const { t } = useTranslation()
  const root = useAuthStore((s) => s.auth.user?.role === 100)
  const client = useQueryClient()
  const mutation = useMutation({
    mutationFn: async (change: { field: ReviewField; enabled: boolean }) => {
      const result = await api.put(`/api/user/${user.id}/cyb-review`, change)
      if (!result.data.success) throw new Error(result.data.message)
    },
    onSuccess: () => client.invalidateQueries({ queryKey: ['users'] }),
    onError: () => toast.error(t('Unable to update CYB review')),
  })
  if (!user.first_cyb_at) return <span>—</span>
  return (
    <div className='grid gap-1'>
      <span className='text-muted-foreground text-xs'>
        {t('First CYB')} · {new Date(user.first_cyb_at * 1000).toLocaleString()}
      </span>
      {(['cyb_request_filter', 'cyb_codex_review'] as const).map((field) => (
        <label key={field} className='flex items-center gap-2'>
          <Switch
            size='sm'
            checked={!!user[field]}
            disabled={
              !root ||
              mutation.isPending ||
              user.role >= 10 ||
              isUserDeleted(user)
            }
            onCheckedChange={(enabled) => mutation.mutate({ field, enabled })}
          />
          {field === 'cyb_request_filter'
            ? t('NewAPI request filter')
            : t('Codex2 enhanced review')}
        </label>
      ))}
    </div>
  )
}
