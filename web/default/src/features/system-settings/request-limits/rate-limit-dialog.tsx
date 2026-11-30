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
import { useQuery } from '@tanstack/react-query'
import { useEffect, useId } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { Dialog } from '@/components/dialog'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { getGroups } from '@/features/users/api'

const rateLimitDialogSchema = z.object({
  groupName: z.string().min(1, 'Group name is required'),
  maxRequests: z
    .number()
    .int()
    .min(0, 'Must be ≥ 0')
    .max(2147483647, 'Must be ≤ 2,147,483,647'),
  maxSuccess: z
    .number()
    .int()
    .min(1, 'Must be ≥ 1')
    .max(2147483647, 'Must be ≤ 2,147,483,647'),
})

type RateLimitDialogFormValues = z.infer<typeof rateLimitDialogSchema>

export type RateLimitEntryData = {
  groupName: string
  maxRequests: number
  maxSuccess: number
}

type RateLimitDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  onSave: (data: RateLimitEntryData) => void
  editData?: RateLimitEntryData | null
  concurrency?: boolean
  existingGroups?: string[]
}

export function RateLimitDialog({
  open,
  onOpenChange,
  onSave,
  editData,
  concurrency = false,
  existingGroups = [],
}: RateLimitDialogProps) {
  const { t } = useTranslation()
  const isEditMode = !!editData
  const formId = useId()
  const groupsQuery = useQuery({
    queryKey: ['groups'],
    queryFn: getGroups,
    staleTime: 5 * 60 * 1000,
    enabled: open && concurrency,
  })
  const groups = [
    ...new Set([
      ...(groupsQuery.data?.data || []),
      ...(editData ? [editData.groupName] : []),
    ]),
  ]
  const schema = rateLimitDialogSchema.refine(
    (values) => !concurrency || values.maxRequests >= 1,
    { path: ['maxRequests'], message: t('Must be ≥ 1') }
  )

  const form = useForm<RateLimitDialogFormValues>({
    resolver: zodResolver(schema),
    defaultValues: {
      groupName: '',
      maxRequests: concurrency ? 4 : 0,
      maxSuccess: 1,
    },
  })

  useEffect(() => {
    if (editData) {
      form.reset(editData)
    } else {
      form.reset({
        groupName: '',
        maxRequests: concurrency ? 4 : 0,
        maxSuccess: 1,
      })
    }
  }, [editData, form, open, concurrency])

  const handleSubmit = (values: RateLimitDialogFormValues) => {
    if (!isEditMode && existingGroups.includes(values.groupName)) {
      form.setError('groupName', { message: t('Group already configured') })
      return
    }
    onSave(values)
    form.reset()
    onOpenChange(false)
  }

  let title = isEditMode
    ? t('Edit group rate limit')
    : t('Add group rate limit')
  if (concurrency) title = t('Per-user concurrency')

  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title={title}
      description={t(
        concurrency
          ? 'All API keys and request groups of a user share this limit.'
          : 'Configure rate limiting rules for a specific user group.'
      )}
      contentClassName='sm:max-w-[500px]'
      contentHeight='auto'
      bodyClassName='space-y-4'
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            onClick={() => onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form={formId}>
            {isEditMode ? t('Update') : t('Add')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id={formId}
          onSubmit={form.handleSubmit(handleSubmit)}
          className='space-y-4'
        >
          <FormField
            control={form.control}
            name='groupName'
            render={({ field }) => (
              <FormItem>
                <FormLabel>
                  {concurrency ? t('Account group') : t('Request group')}
                </FormLabel>
                <FormControl>
                  {concurrency ? (
                    <Select
                      value={field.value}
                      onValueChange={field.onChange}
                      disabled={isEditMode}
                    >
                      <SelectTrigger>
                        <SelectValue placeholder={t('Select group')} />
                      </SelectTrigger>
                      <SelectContent>
                        {groups.map((group) => (
                          <SelectItem key={group} value={group}>
                            {group}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  ) : (
                    <Input
                      placeholder={t('e.g., default, vip, premium')}
                      {...field}
                      disabled={isEditMode}
                    />
                  )}
                </FormControl>
                <FormDescription>
                  {groupsQuery.isError && concurrency
                    ? t('Failed to load groups')
                    : null}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='maxRequests'
            render={({ field }) => (
              <FormItem>
                <FormLabel>
                  {concurrency
                    ? t('Per-user concurrency')
                    : t('Max Requests (including failures)')}
                </FormLabel>
                <FormControl>
                  <div className='flex items-center gap-2'>
                    <Input
                      type='number'
                      min={concurrency ? 1 : 0}
                      max={2147483647}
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
                  {concurrency
                    ? t(
                        'Default per user: 4. Personal overrides take priority.'
                      )
                    : t('Total requests allowed per period. 0 = unlimited.')}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          {!concurrency && (
            <FormField
              control={form.control}
              name='maxSuccess'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Max Successful Requests')}</FormLabel>
                  <FormControl>
                    <div className='flex items-center gap-2'>
                      <Input
                        type='number'
                        min={1}
                        max={2147483647}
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
                    {t('Only successful requests count toward this limit.')}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          )}
        </form>
      </Form>
    </Dialog>
  )
}
