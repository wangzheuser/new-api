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
import { useQuery } from '@tanstack/react-query'
import type { TFunction } from 'i18next'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { ErrorState } from '@/components/error-state'
import {
  Accordion,
  AccordionContent,
  AccordionItem,
  AccordionTrigger,
} from '@/components/ui/accordion'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { getRequestAttemptLogs } from '../../api'
import type { UsageLog } from '../../data/schema'
import {
  canShowRetryDetails,
  normalizeRequestAttempts,
  type RequestAttempt,
} from '../../lib/request-attempts'

interface RetryDetailsProps {
  log: UsageLog
  isAdmin: boolean
  open: boolean
}

function streamStateLabel(t: TFunction, state: string): string {
  switch (state) {
    case 'headers_only':
      return t('Only headers or keepalives sent')
    case 'no_event':
      return t('No stream event recorded')
    case 'event_written':
      return t('Response event sent')
    case 'error_frame':
      return t('Error event sent')
    case 'initial_rejection':
      return t('First event rejected by upstream')
    case 'upstream_event_seen':
      return t('Upstream event received')
    case 'client_unavailable':
      return t('Client disconnected')
    default:
      return state
  }
}

function decisionLabel(t: TFunction, reason?: string): string {
  switch (reason) {
    case 'first_payload_timeout':
      return t('First stream payload timed out')
    case 'no_available_channel':
      return t('No available channel')
    case 'no_available_key':
      return t('No available channel key')
    case 'channel_selection_failed':
      return t('Channel selection failed')
    case 'attempt_budget_exhausted':
      return t('Attempt limit reached')
    case 'client_response_committed':
      return t('Response already delivered')
    case 'provider_bound_state':
      return t('Request bound to original upstream')
    case 'multi_key_failover':
      return t('Switch channel key')
    case 'retry_status_matched':
      return t('Status matches retry rules')
    case 'pinned_channel':
      return t('Fixed channel constraint')
    case 'strict_session':
      return t('Session prevents switching channels')
    case 'status_not_retryable':
      return t('Status not eligible for retry')
    case 'non_retryable_error':
      return t('Error cannot be retried')
    case 'request_failed':
      return t('Request failed')
    default:
      return reason ?? ''
  }
}

export function RetryAttemptList(props: {
  attempts: RequestAttempt[]
  incomplete: boolean
  stopReason?: string
  used?: number
  limit?: number
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return (
    <div className='min-w-0 space-y-3'>
      {props.incomplete && (
        <p role='status' className='text-muted-foreground text-xs'>
          {t('Historical retry details are incomplete')}
        </p>
      )}
      {props.attempts.length === 0 && (
        <p className='text-muted-foreground text-xs'>
          {t('No attempt errors were recorded')}
        </p>
      )}
      {props.attempts.map((attempt, index) => (
        <div
          key={attempt.attempt ?? `unknown-${index}`}
          className='min-w-0 space-y-2 rounded-md border p-3 text-xs'
        >
          <div className='flex min-w-0 flex-wrap items-center gap-2'>
            <span className='font-medium'>
              {attempt.attempt === null
                ? t('Unknown attempt')
                : t('Attempt {{number}}', { number: attempt.attempt })}
            </span>
            <span className='[overflow-wrap:anywhere]'>
              {t('Channel')}: {attempt.channel}
              {attempt.channelName ? ` (${attempt.channelName})` : ''}
            </span>
            {attempt.statusCode !== null && (
              <span>
                {t('Error status code')}: {attempt.statusCode}
              </span>
            )}
            {attempt.errorCode !== undefined && (
              <span className='[overflow-wrap:anywhere]'>
                {t('Error code')}: {attempt.errorCode}
              </span>
            )}
            <CopyButton
              value={attempt.message}
              size='icon'
              className='ml-auto size-6'
            />
          </div>
          {attempt.upstreamStatus !== undefined && (
            <p>
              {t('Upstream HTTP status')}: {attempt.upstreamStatus}
            </p>
          )}
          {attempt.streamState && (
            <p>
              {t('Stream Status')}: {streamStateLabel(t, attempt.streamState)}
            </p>
          )}
          {attempt.decision && (
            <p>
              {attempt.decision.action === 'retry' ? t('Retry') : t('Stop')} ·{' '}
              {decisionLabel(t, attempt.decision.reason)}
            </p>
          )}
          <p className='[overflow-wrap:anywhere] whitespace-pre-wrap'>
            {attempt.message || t('No error message was recorded')}
          </p>
        </div>
      ))}
      {props.stopReason && (
        <div className='space-y-1 text-xs [overflow-wrap:anywhere]'>
          <p>
            {t('Final stop reason')}: {decisionLabel(t, props.stopReason)}
          </p>
          {Number.isSafeInteger(props.limit) &&
            props.used !== undefined &&
            props.used > 0 &&
            props.used <= (props.limit ?? 0) && (
              <p>
                {t('Attempts: {{used}} / {{limit}}', {
                  used: formatNumber(props.used, locale),
                  limit: formatNumber(props.limit, locale),
                })}
              </p>
            )}
        </div>
      )}
    </div>
  )
}

export function RetryDetails(props: RetryDetailsProps) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const visible = canShowRetryDetails(props.log, props.isAdmin)
  const query = useQuery({
    queryKey: ['usage-logs', 'retry-details', props.log.request_id],
    enabled: visible && props.open && expanded,
    queryFn: ({ signal }) =>
      getRequestAttemptLogs(props.log.request_id, signal),
    staleTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  })
  if (!visible) return null
  const details = query.data
    ? normalizeRequestAttempts(query.data, props.log)
    : null
  return (
    <Accordion
      className='min-w-0'
      value={expanded ? ['attempts'] : []}
      onValueChange={(value) => setExpanded(value.includes('attempts'))}
    >
      <AccordionItem value='attempts'>
        <AccordionTrigger className='text-xs'>
          {t('Retry details')}
        </AccordionTrigger>
        <AccordionContent>
          <p className='text-muted-foreground mb-3 text-xs'>
            {t('Original attempt errors; the final result is shown separately')}
          </p>
          {query.isFetching && (
            <div role='status' aria-label={t('Loading...')}>
              <Skeleton className='mb-2 h-4 w-2/3' />
              <Skeleton className='h-12 w-full' />
            </div>
          )}
          {query.isError && !query.isFetching && (
            <ErrorState
              title={t('Failed to load retry details')}
              onRetry={() => void query.refetch()}
              className='min-h-0 py-3'
            />
          )}
          {details && !query.isError && !query.isFetching && (
            <>
              <RetryAttemptList {...details} />
              <Button
                variant='ghost'
                size='sm'
                className='mt-2'
                onClick={() => void query.refetch()}
              >
                {t('Refresh')}
              </Button>
            </>
          )}
        </AccordionContent>
      </AccordionItem>
    </Accordion>
  )
}
