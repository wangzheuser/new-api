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
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'

import { useUpdateOption } from '../hooks/use-update-option'
import { RateLimitVisualEditor } from './rate-limit-visual-editor'

export function ConcurrencyLimitSection(props: { value: string }) {
  const { t } = useTranslation()
  const [value, setValue] = useState(props.value)
  const updateOption = useUpdateOption()
  useEffect(() => {
    setValue(props.value)
  }, [props.value])
  return (
    <section className='mb-8 space-y-4' aria-label={t('Per-user concurrency')}>
      <div className='flex flex-wrap items-start justify-between gap-4'>
        <div className='space-y-1'>
          <h3 className='font-medium'>{t('Per-user concurrency')}</h3>
          <p className='text-muted-foreground text-sm'>
            {t('Default per user: 4. Personal overrides take priority.')}
          </p>
          <p className='text-muted-foreground text-sm'>
            {t('All API keys and request groups of a user share this limit.')}
          </p>
        </div>
        <Button
          type='button'
          disabled={updateOption.isPending || value === props.value}
          onClick={() =>
            updateOption.mutate({ key: 'GroupConcurrencyLimits', value })
          }
        >
          {t('Save concurrency limits')}
        </Button>
      </div>
      <RateLimitVisualEditor concurrency value={value} onChange={setValue} />
    </section>
  )
}
