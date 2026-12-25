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
import { ChevronDown, Globe } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Button } from '@/components/ui/button'
import { ButtonGroup } from '@/components/ui/button-group'
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from '@/components/ui/item'
import {
  Popover,
  PopoverContent,
  PopoverTitle,
  PopoverTrigger,
} from '@/components/ui/popover'
import { useApiInfo } from '@/features/dashboard/hooks/use-status-data'
import { useStatus } from '@/hooks/use-status'
import {
  otherApiAddresses,
  resolvePublicAddresses,
} from '@/lib/public-addresses'

const addressWidth =
  'max-w-[min(32rem,calc(100cqw-8.5rem))] @xl/content:max-w-[min(32rem,calc(100cqw-18rem))]'

export function ApiAddresses() {
  const { t } = useTranslation()
  const { status } = useStatus()
  const { items } = useApiInfo()
  const { openAIBaseUrl } = resolvePublicAddresses(status)
  const alternatives = otherApiAddresses(items, openAIBaseUrl)
  const copyLabel = `${t('Copy URL')} ${openAIBaseUrl}`
  const label = (
    <>
      <Globe
        aria-hidden='true'
        className='text-muted-foreground @max-sm/content:hidden'
      />
      <span className='min-w-0 leading-4 [overflow-wrap:anywhere] whitespace-normal @max-sm/content:text-xs @max-sm/content:tracking-tight'>
        {openAIBaseUrl}
      </span>
    </>
  )

  if (!alternatives.length) {
    return (
      <CopyButton
        variant='outline'
        size='sm'
        className={`h-auto min-h-7 gap-1.5 py-1 transition-colors ${addressWidth}`}
        iconClassName='text-muted-foreground order-last'
        value={openAIBaseUrl}
        aria-label={copyLabel}
      >
        {label}
      </CopyButton>
    )
  }

  return (
    <Popover>
      <ButtonGroup aria-label={t('API Addresses')} className={addressWidth}>
        <PopoverTrigger
          render={
            <Button
              variant='outline'
              size='sm'
              className='h-auto min-h-7 min-w-0 shrink gap-1.5 py-1 transition-colors @max-sm/content:gap-0.5 @max-sm/content:px-1'
            />
          }
          aria-label={`${openAIBaseUrl} ${t('Other addresses')}`}
        >
          {label}
          <ChevronDown
            aria-hidden='true'
            className='text-muted-foreground size-3.5 @max-sm/content:size-3'
          />
        </PopoverTrigger>
        <CopyButton
          variant='outline'
          size='sm'
          className='text-muted-foreground h-auto min-h-7 w-8 p-0 transition-colors @max-sm/content:w-7'
          value={openAIBaseUrl}
          aria-label={copyLabel}
        />
      </ButtonGroup>
      <PopoverContent
        align='end'
        sideOffset={6}
        className='max-h-[min(28rem,var(--available-height))] w-96 max-w-[calc(100vw-2rem)] overflow-y-auto'
      >
        <PopoverTitle>{t('Other addresses')}</PopoverTitle>
        <ItemGroup>
          {alternatives.map(({ url, route, description }) => (
            <Item
              key={url}
              role='listitem'
              variant='muted'
              size='xs'
              className='flex-nowrap'
            >
              <ItemContent className='min-w-0 gap-1'>
                <ItemTitle className='line-clamp-none [overflow-wrap:anywhere]'>
                  {route}
                </ItemTitle>
                <code className='text-xs [overflow-wrap:anywhere] select-all'>
                  {url}
                </code>
                {description && description !== route && (
                  <ItemDescription className='line-clamp-none [overflow-wrap:anywhere]'>
                    {description}
                  </ItemDescription>
                )}
              </ItemContent>
              <ItemActions>
                <CopyButton
                  size='sm'
                  value={url}
                  aria-label={`${t('Copy URL')} ${url}`}
                />
              </ItemActions>
            </Item>
          ))}
        </ItemGroup>
      </PopoverContent>
    </Popover>
  )
}
