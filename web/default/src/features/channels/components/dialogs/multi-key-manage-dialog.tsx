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
import { useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Loader2,
  Play,
  RefreshCw,
  RotateCw,
  ShieldOff,
  Square,
  Trash2,
  Power,
  PowerOff,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { ComboboxInput } from '@/components/ui/combobox-input'
import { Label } from '@/components/ui/label'
import {
  Progress,
  ProgressLabel,
  ProgressValue,
} from '@/components/ui/progress'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { useAuthStore } from '@/stores/auth-store'

import { getMultiKeyStatus, manageMultiKeys } from '../../api'
import { MULTI_KEY_FILTER_OPTIONS } from '../../constants'
import { useMultiKeyTest } from '../../hooks/use-multi-key-test'
import {
  channelsQueryKeys,
  formatTimestamp,
  getMultiKeyCooldownMinutes,
  getMultiKeyEffectiveStatusConfig,
  getMultiKeyConfirmMessage,
  getMultiKeyTestActionIndexes,
  isDestructiveAction,
} from '../../lib'
import {
  CHANNEL_TEST_ENDPOINTS,
  channelTestEndpointSupportsStream,
} from '../../lib/channel-test-endpoints'
import {
  DEFAULT_CHANNEL_TEST_PROMPT,
  MAX_CHANNEL_TEST_PROMPT_BYTES,
  getChannelTestPromptByteLength,
  readChannelTestPrompt,
  writeChannelTestPrompt,
} from '../../lib/channel-test-prompt'
import { parseModelsList } from '../../lib/channel-utils'
import type {
  KeyStatus,
  MultiKeyConfirmAction,
  MultiKeyManageParams,
  MultiKeyTestResult,
} from '../../types'
import { useChannels } from '../channels-provider'
import { MultiKeyCooldowns } from './multi-key-cooldowns'
import { StatisticsCard } from './multi-key-statistics-card'
import { MultiKeyTableRowActions } from './multi-key-table-row-actions'
import { MultiKeyTestDetailsDialog } from './multi-key-test-details-dialog'
import { MultiKeyTestResultBadge } from './multi-key-test-result'

type MultiKeyManageDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

const manageActions: Record<
  MultiKeyConfirmAction['type'],
  MultiKeyManageParams['action']
> = {
  enable: 'enable_key',
  disable: 'disable_key',
  delete: 'delete_key',
  'enable-all': 'enable_all_keys',
  'disable-all': 'disable_all_keys',
  'delete-disabled': 'delete_disabled_keys',
  'enable-available': 'enable_keys',
  'disable-unavailable': 'disable_keys',
}

export function MultiKeyManageDialog({
  open,
  onOpenChange,
}: MultiKeyManageDialogProps) {
  const { t } = useTranslation()
  const { currentRow } = useChannels()
  const testModels = useMemo(
    () => parseModelsList(currentRow?.models ?? ''),
    [currentRow?.models]
  )
  const preferredTestModel = currentRow?.test_model?.trim()
  const initialTestModel =
    preferredTestModel && testModels.includes(preferredTestModel)
      ? preferredTestModel
      : (testModels[0] ?? '')
  const [testModel, setTestModel] = useState(initialTestModel)
  const [endpointType, setEndpointType] = useState('auto')
  const [isStreamTest, setIsStreamTest] = useState(false)
  const [testPrompt, setTestPrompt] = useState(() =>
    currentRow
      ? readChannelTestPrompt(currentRow.id)
      : DEFAULT_CHANNEL_TEST_PROMPT
  )
  const endpointSelectItems = useMemo(
    () =>
      CHANNEL_TEST_ENDPOINTS.map((option) => ({
        value: option.value,
        label: t(option.label),
      })),
    [t]
  )
  const queryClient = useQueryClient()
  const currentUser = useAuthStore((s) => s.auth.user)
  const canEditSensitive = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )

  // Data state
  const [isLoading, setIsLoading] = useState(false)
  const [keys, setKeys] = useState<KeyStatus[]>([])
  const [currentPage, setCurrentPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [keyCount, setKeyCount] = useState(0)
  const [keyPoolVersion, setKeyPoolVersion] = useState('')
  const latestStatusRequest = useRef(0)
  const displayedPoolVersion = useRef('')
  const displayedChannel = useRef<number | null>(null)
  const [totalPages, setTotalPages] = useState(0)
  const [enabledCount, setEnabledCount] = useState(0)
  const [manualDisabledCount, setManualDisabledCount] = useState(0)
  const [autoDisabledCount, setAutoDisabledCount] = useState(0)
  const [temporaryDisabledCount, setTemporaryDisabledCount] = useState(0)
  const [nowSeconds, setNowSeconds] = useState(() => Date.now() / 1000)
  // UI state
  const [statusFilter, setStatusFilter] = useState<number | null>(null)
  const [confirmAction, setConfirmAction] =
    useState<MultiKeyConfirmAction | null>(null)
  const [isPerformingAction, setIsPerformingAction] = useState(false)
  const [detailsResult, setDetailsResult] = useState<MultiKeyTestResult | null>(
    null
  )
  const streamDisabled = !channelTestEndpointSupportsStream(endpointType)
  const effectiveStreamTest = !streamDisabled && isStreamTest
  const testPromptByteLength = useMemo(
    () => getChannelTestPromptByteLength(testPrompt),
    [testPrompt]
  )
  const testPromptError = useMemo(() => {
    if (!testPrompt.trim()) return t('Test prompt is required.')
    if (testPromptByteLength > MAX_CHANNEL_TEST_PROMPT_BYTES) {
      return t('Test prompt must not exceed 16 KiB.')
    }
    return undefined
  }, [t, testPrompt, testPromptByteLength])
  const isTestSettingsValid = Boolean(testModel && !testPromptError)
  const multiKeyTest = useMultiKeyTest({
    channelId: currentRow?.id ?? 0,
    open,
    keyPoolVersion,
    model: testModel,
    endpointType,
    stream: effectiveStreamTest,
    userPrompt: testPrompt,
  })
  const hasActiveTest =
    multiKeyTest.runState === 'running' || multiKeyTest.testingKeys.size > 0

  // Reset and load data when dialog opens
  useEffect(() => {
    if (open && currentRow) {
      displayedChannel.current = currentRow.id
      displayedPoolVersion.current = ''
      setKeyPoolVersion('')
      setKeyCount(0)
      setKeys([])
      setConfirmAction(null)
      setIsPerformingAction(false)
      setNowSeconds(Date.now() / 1000)
      setCurrentPage(1)
      setStatusFilter(null)
      setTestModel(initialTestModel)
      setEndpointType('auto')
      setIsStreamTest(false)
      setTestPrompt(readChannelTestPrompt(currentRow.id))
      multiKeyTest.reset()
      void loadKeyStatus(1, pageSize, null)
    }
    return () => {
      displayedChannel.current = null
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, currentRow?.id])

  useEffect(() => {
    if (!open) return
    const timer = window.setInterval(() => {
      setNowSeconds(Date.now() / 1000)
      void loadKeyStatus()
    }, 30_000)
    return () => window.clearInterval(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, currentRow?.id, currentPage, pageSize, statusFilter])

  const loadKeyStatus = async (
    page: number = currentPage,
    size: number = pageSize,
    status: number | null = statusFilter
  ) => {
    if (!currentRow || displayedChannel.current !== currentRow.id) return

    const requestId = ++latestStatusRequest.current
    const isCurrentRequest = () =>
      requestId === latestStatusRequest.current &&
      displayedChannel.current === currentRow.id
    setIsLoading(true)
    try {
      const response = await getMultiKeyStatus(
        currentRow.id,
        page,
        size,
        status === null ? undefined : status
      )

      if (!isCurrentRequest()) return
      if (response.success && response.data) {
        const version = response.data.key_pool_version
        if (displayedPoolVersion.current !== version) {
          displayedPoolVersion.current = version
          multiKeyTest.reset()
          setDetailsResult(null)
        }
        setKeyPoolVersion(version)
        setKeyCount(response.data.key_count)
        setKeys(response.data.keys || [])
        setCurrentPage(response.data.page || 1)
        setPageSize(response.data.page_size || 10)
        setTotalPages(response.data.total_pages || 0)
        setEnabledCount(response.data.enabled_count || 0)
        setManualDisabledCount(response.data.manual_disabled_count || 0)
        setAutoDisabledCount(response.data.auto_disabled_count || 0)
        setTemporaryDisabledCount(response.data.temporary_disabled_count || 0)
      } else {
        toast.error(response.message || t('Failed to load key status'))
      }
    } catch (error: unknown) {
      if (isCurrentRequest()) {
        toast.error(
          error instanceof Error
            ? error.message
            : t('Failed to load key status')
        )
      }
    } finally {
      if (isCurrentRequest()) setIsLoading(false)
    }
  }

  const handleStatusFilterChange = (value: string) => {
    const newFilter = value === 'all' ? null : Number.parseInt(value)
    setStatusFilter(newFilter)
    setCurrentPage(1)
    loadKeyStatus(1, pageSize, newFilter)
  }

  const handlePageChange = (newPage: number) => {
    setCurrentPage(newPage)
    loadKeyStatus(newPage, pageSize)
  }

  const confirm = (action: MultiKeyConfirmAction) => {
    if (keyPoolVersion) setConfirmAction({ ...action, keyPoolVersion })
  }

  const performAction = async () => {
    if (!confirmAction?.keyPoolVersion || !currentRow) return
    const { type, keyIndex, keyIndexes } = confirmAction
    if (
      !canEditSensitive &&
      (type === 'delete' || type === 'delete-disabled')
    ) {
      setConfirmAction(null)
      return
    }

    setIsPerformingAction(true)
    try {
      const response = await manageMultiKeys({
        channel_id: currentRow.id,
        action: manageActions[type],
        key_index: keyIndex,
        key_indexes: keyIndexes,
        key_pool_version: confirmAction.keyPoolVersion,
      })
      void queryClient.invalidateQueries({
        queryKey: channelsQueryKeys.lists(),
      })
      if (displayedChannel.current !== currentRow.id) return
      const message = response.message_key
        ? t(response.message_key, {
            ...response.message_params,
            defaultValue: response.message,
          })
        : response.message
      if (response.success) {
        toast.success(message || t('Operation successful'))
      } else {
        toast.error(message || t('Operation failed'))
      }
      const bulk =
        type.includes('all') ||
        type === 'delete-disabled' ||
        keyIndexes !== undefined
      void loadKeyStatus(response.success && bulk ? 1 : currentPage, pageSize)
    } catch (error: unknown) {
      if (displayedChannel.current !== currentRow.id) return
      toast.error(
        error instanceof Error ? error.message : t('Operation failed')
      )
      void loadKeyStatus()
    } finally {
      if (displayedChannel.current === currentRow.id) {
        setIsPerformingAction(false)
        setConfirmAction(null)
      }
    }
  }

  const renderStatusBadge = (key: KeyStatus) => {
    const config = getMultiKeyEffectiveStatusConfig(key)
    return (
      <StatusBadge
        label={t(config.label)}
        variant={config.variant}
        showDot
        copyable={false}
      />
    )
  }

  const formatKeyTimestamp = (timestamp?: number) => {
    if (!timestamp) return '-'
    return formatTimestamp(timestamp)
  }

  const formatDisabledTime = (key: KeyStatus) => {
    if (key.temporary_disabled && key.disabled_until) {
      const remainingMinutes = getMultiKeyCooldownMinutes(
        key.disabled_until,
        nowSeconds
      )
      return t('Recovers in {{count}} minutes', { count: remainingMinutes })
    }
    return formatKeyTimestamp(key.disabled_time)
  }

  const testActionIndexes = getMultiKeyTestActionIndexes(
    multiKeyTest.results.values(),
    keyPoolVersion
  )
  const abnormalIndexes = [...multiKeyTest.results.values()]
    .filter((result) => !result.success)
    .map((result) => result.key_index)
  const showTestSummary =
    multiKeyTest.runState !== 'idle' || multiKeyTest.summary.completed > 0
  const progress =
    multiKeyTest.runTotal > 0
      ? (multiKeyTest.runCompleted / multiKeyTest.runTotal) * 100
      : 0
  let testProgressLabel = t('Testing completed')
  if (multiKeyTest.runState === 'running') {
    testProgressLabel = t('Testing keys')
  } else if (multiKeyTest.runState === 'stopped') {
    testProgressLabel = t('Testing stopped')
  }

  let keyTableFallback = (
    <div className='text-muted-foreground py-12 text-center'>
      {t('No keys found')}
    </div>
  )
  if (isLoading) {
    keyTableFallback = (
      <div className='flex items-center justify-center py-12'>
        <Loader2 className='text-muted-foreground h-8 w-8 animate-spin' />
      </div>
    )
  }

  const startAllKeyTests = async () => {
    if (!currentRow || keyCount <= 0 || !isTestSettingsValid) return
    await multiKeyTest.startBatch(
      Array.from({ length: keyCount }, (_, index) => index),
      true
    )
  }

  if (!currentRow) return null

  return (
    <>
      <Dialog
        open={open}
        onOpenChange={onOpenChange}
        title={
          <>
            {t('Multi-Key Management')}
            <StatusBadge
              label={currentRow.name}
              variant='neutral'
              copyable={false}
            />
            {currentRow.channel_info?.multi_key_mode && (
              <StatusBadge
                label={
                  currentRow.channel_info.multi_key_mode === 'random'
                    ? t('Random')
                    : t('Polling')
                }
                variant='neutral'
                copyable={false}
              />
            )}
          </>
        }
        description={t(
          'Manage multi-key status and configuration for this channel'
        )}
        contentClassName='flex w-[calc(100vw-2rem)] max-w-[1400px] flex-col sm:max-w-[min(1400px,calc(100vw-2rem))]'
        titleClassName='flex items-center gap-2'
        contentHeight='min(72vh, 720px)'
        bodyClassName='space-y-4'
      >
        <div className='flex min-h-0 flex-1 flex-col space-y-4 overflow-hidden'>
          <section className='bg-muted/25 shrink-0 space-y-3 rounded-md border p-3'>
            <h2 className='text-sm font-medium'>{t('Test settings')}</h2>
            <div className='grid gap-3 md:grid-cols-2 xl:grid-cols-[minmax(180px,1fr)_minmax(260px,1.4fr)_minmax(150px,0.6fr)]'>
              <div className='grid min-w-0 gap-2'>
                <Label htmlFor='multi-key-test-model'>{t('Model')}</Label>
                {testModels.length > 0 ? (
                  <ComboboxInput
                    id='multi-key-test-model'
                    value={testModel}
                    options={testModels.map((model) => ({
                      value: model,
                      label: model,
                    }))}
                    onValueChange={(value) => {
                      setTestModel(value)
                      multiKeyTest.reset()
                      setDetailsResult(null)
                    }}
                    placeholder={t('Select a model')}
                    disabled={hasActiveTest}
                    className='w-full'
                  />
                ) : (
                  <p className='text-muted-foreground flex h-9 items-center text-sm'>
                    {t('No channel models configured.')}
                  </p>
                )}
              </div>

              <div className='grid min-w-0 gap-2'>
                <Label htmlFor='multi-key-test-endpoint'>
                  {t('Endpoint Type')}
                </Label>
                <Select
                  items={endpointSelectItems}
                  value={endpointType}
                  disabled={hasActiveTest}
                  onValueChange={(value) => {
                    if (value === null) return
                    setEndpointType(value)
                    if (!channelTestEndpointSupportsStream(value)) {
                      setIsStreamTest(false)
                    }
                    multiKeyTest.reset()
                    setDetailsResult(null)
                  }}
                >
                  <SelectTrigger
                    id='multi-key-test-endpoint'
                    className='w-full min-w-0'
                  >
                    <SelectValue
                      className='min-w-0 truncate'
                      placeholder={t('Auto detect (default)')}
                    />
                  </SelectTrigger>
                  <SelectContent alignItemWithTrigger={false}>
                    <SelectGroup>
                      {endpointSelectItems.map((option) => (
                        <SelectItem key={option.value} value={option.value}>
                          {option.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </div>

              <div className='grid content-start gap-2'>
                <Label htmlFor='multi-key-test-stream'>
                  {t('Stream Mode')}
                </Label>
                <div className='flex h-9 items-center gap-2'>
                  <Switch
                    id='multi-key-test-stream'
                    checked={effectiveStreamTest}
                    onCheckedChange={(checked) => {
                      setIsStreamTest(checked)
                      multiKeyTest.reset()
                      setDetailsResult(null)
                    }}
                    disabled={streamDisabled || hasActiveTest}
                  />
                  <span className='text-sm'>
                    {effectiveStreamTest ? t('Enabled') : t('Disabled')}
                  </span>
                </div>
                <p className='text-muted-foreground text-xs'>
                  {streamDisabled
                    ? t('The selected endpoint does not support streaming.')
                    : t('Enable streaming mode for the test request.')}
                </p>
              </div>
            </div>

            <div className='grid gap-2'>
              <Label htmlFor='multi-key-test-prompt'>{t('Test Prompt')}</Label>
              <Textarea
                id='multi-key-test-prompt'
                value={testPrompt}
                onChange={(event) => {
                  const prompt = event.target.value
                  setTestPrompt(prompt)
                  writeChannelTestPrompt(currentRow.id, prompt)
                  multiKeyTest.reset()
                  setDetailsResult(null)
                }}
                rows={2}
                maxLength={MAX_CHANNEL_TEST_PROMPT_BYTES}
                disabled={hasActiveTest}
                aria-invalid={Boolean(testPromptError)}
              />
              {testPromptError ? (
                <p role='alert' className='text-destructive text-xs'>
                  {testPromptError}
                </p>
              ) : (
                <p className='text-muted-foreground text-xs'>
                  {t(
                    'Testing sends a real upstream request and may incur provider charges. Custom prompts use a maximum output of 1024 tokens.'
                  )}
                </p>
              )}
            </div>
          </section>

          {/* Statistics */}
          <div className='grid shrink-0 grid-cols-2 gap-3 lg:grid-cols-4'>
            <StatisticsCard
              label={t(showTestSummary ? 'Tested' : 'Enabled')}
              count={
                showTestSummary ? multiKeyTest.summary.completed : enabledCount
              }
              total={keyCount}
            />
            {!showTestSummary && (
              <StatisticsCard
                label={t('Temporary Disabled')}
                count={temporaryDisabledCount}
                total={keyCount}
              />
            )}
            <StatisticsCard
              label={t(showTestSummary ? 'Available' : 'Manual Disabled')}
              count={
                showTestSummary
                  ? multiKeyTest.summary.available
                  : manualDisabledCount
              }
              total={keyCount}
            />
            <StatisticsCard
              label={t(showTestSummary ? 'Abnormal' : 'Auto Disabled')}
              count={
                showTestSummary
                  ? multiKeyTest.summary.abnormal
                  : autoDisabledCount
              }
              total={keyCount}
            />
          </div>

          {multiKeyTest.runState !== 'idle' && (
            <div className='bg-muted/35 shrink-0 rounded-md border p-3'>
              <Progress value={progress}>
                <ProgressLabel>{testProgressLabel}</ProgressLabel>
                <ProgressValue>
                  {() =>
                    `${multiKeyTest.runCompleted} / ${multiKeyTest.runTotal}`
                  }
                </ProgressValue>
              </Progress>
            </div>
          )}

          <Separator className='shrink-0' />

          {/* Toolbar */}
          <div className='flex shrink-0 flex-wrap items-center justify-between gap-2'>
            <Select
              items={MULTI_KEY_FILTER_OPTIONS.map((option) => ({
                value: option.value,
                label: t(option.label),
              }))}
              value={statusFilter === null ? 'all' : statusFilter.toString()}
              onValueChange={(v) => v !== null && handleStatusFilterChange(v)}
            >
              <SelectTrigger className='w-40'>
                <SelectValue placeholder={t('All Status')} />
              </SelectTrigger>
              <SelectContent alignItemWithTrigger={false}>
                <SelectGroup>
                  {MULTI_KEY_FILTER_OPTIONS.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {t(option.label)}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>

            <div className='flex flex-wrap items-center justify-end gap-2'>
              {multiKeyTest.runState === 'running' ? (
                <Button
                  variant='outline'
                  size='sm'
                  onClick={multiKeyTest.stopBatch}
                >
                  <Square className='h-4 w-4' />
                  {t('Stop testing')}
                </Button>
              ) : (
                <Button
                  variant='default'
                  size='sm'
                  onClick={() => void startAllKeyTests()}
                  disabled={
                    !keyPoolVersion ||
                    keyCount === 0 ||
                    !isTestSettingsValid ||
                    hasActiveTest
                  }
                >
                  <Play className='h-4 w-4' />
                  {t('Test all keys')}
                </Button>
              )}

              {abnormalIndexes.length > 0 &&
                multiKeyTest.runState !== 'running' && (
                  <Button
                    variant='outline'
                    size='sm'
                    onClick={() =>
                      void multiKeyTest.startBatch(abnormalIndexes)
                    }
                    disabled={hasActiveTest || !isTestSettingsValid}
                  >
                    <RotateCw className='h-4 w-4' />
                    {t('Retest abnormal')}
                  </Button>
                )}

              {testActionIndexes.unavailable.length > 0 &&
                multiKeyTest.runState !== 'running' && (
                  <Button
                    variant='outline'
                    size='sm'
                    onClick={() =>
                      confirm({
                        type: 'disable-unavailable',
                        keyIndexes: testActionIndexes.unavailable,
                      })
                    }
                  >
                    <ShieldOff className='h-4 w-4' />
                    {t('Disable unavailable')}
                  </Button>
                )}

              {testActionIndexes.available.length > 0 &&
                multiKeyTest.runState !== 'running' && (
                  <Button
                    variant='outline'
                    size='sm'
                    onClick={() =>
                      confirm({
                        type: 'enable-available',
                        keyIndexes: testActionIndexes.available,
                      })
                    }
                  >
                    <CheckCircle2 className='h-4 w-4' />
                    {t('Enable available')}
                  </Button>
                )}
              <Button
                variant='outline'
                size='sm'
                onClick={() => loadKeyStatus()}
                disabled={isLoading}
              >
                <RefreshCw className='h-4 w-4' />
              </Button>

              {manualDisabledCount +
                autoDisabledCount +
                temporaryDisabledCount >
                0 && (
                <Button
                  variant='default'
                  size='sm'
                  onClick={() => confirm({ type: 'enable-all' })}
                >
                  <Power className='mr-2 h-4 w-4' />
                  {t('Enable All')}
                </Button>
              )}

              {enabledCount > 0 && (
                <Button
                  variant='destructive'
                  size='sm'
                  onClick={() => confirm({ type: 'disable-all' })}
                >
                  <PowerOff className='mr-2 h-4 w-4' />
                  {t('Disable All')}
                </Button>
              )}

              {autoDisabledCount > 0 && (
                <Button
                  variant='destructive'
                  size='sm'
                  onClick={() => {
                    if (!canEditSensitive) return
                    confirm({ type: 'delete-disabled' })
                  }}
                  disabled={!canEditSensitive}
                  title={
                    canEditSensitive
                      ? undefined
                      : t('No permission to perform this action')
                  }
                >
                  <Trash2 className='mr-2 h-4 w-4' />
                  {t('Delete Auto-Disabled')}
                </Button>
              )}
            </div>
          </div>
          {!canEditSensitive && (
            <p className='text-muted-foreground text-xs'>
              {t('No permission to perform this action')}
            </p>
          )}

          {/* Table */}
          <div className='min-h-0 flex-1 overflow-auto rounded-md border'>
            {keys.length > 0 && !isLoading ? (
              <StaticDataTable
                className='rounded-none border-0'
                tableClassName='min-w-[1100px]'
                data={keys}
                getRowKey={(key) => key.index}
                columns={[
                  {
                    id: 'index',
                    header: t('Index'),
                    className: 'w-20',
                    cellClassName: 'font-mono text-sm',
                    cell: (key) => `#${key.index + 1}`,
                  },
                  {
                    id: 'status',
                    header: t('Status'),
                    className: 'w-32',
                    cell: (key) => renderStatusBadge(key),
                  },
                  {
                    id: 'reason',
                    header: t('Disabled Reason'),
                    className: 'min-w-[200px]',
                    cellClassName: 'max-w-xs text-sm',
                    cell: (key) =>
                      key.cooldowns?.length ? (
                        <MultiKeyCooldowns
                          channelId={currentRow.id}
                          key={keyPoolVersion}
                          keyIndex={key.index}
                          keyPoolVersion={keyPoolVersion}
                          cooldowns={key.cooldowns}
                          canEdit={canEditSensitive}
                          onChange={() => {
                            void loadKeyStatus()
                            queryClient.invalidateQueries({
                              queryKey: channelsQueryKeys.lists(),
                            })
                          }}
                        />
                      ) : (
                        key.reason || '-'
                      ),
                  },
                  {
                    id: 'disabled-time',
                    header: t('Disabled Time'),
                    className: 'w-44',
                    cellClassName: 'text-muted-foreground text-sm',
                    cell: (key) => formatDisabledTime(key),
                  },
                  {
                    id: 'status-code',
                    header: t('HTTP Status'),
                    className: 'w-28',
                    cellClassName: 'text-muted-foreground text-sm',
                    cell: (key) => key.last_status_code || '-',
                  },
                  {
                    id: 'test-result',
                    header: t('Test result'),
                    className: 'w-44',
                    cell: (key) => (
                      <MultiKeyTestResultBadge
                        result={multiKeyTest.results.get(key.index)}
                        isTesting={multiKeyTest.testingKeys.has(key.index)}
                        onShowDetails={setDetailsResult}
                      />
                    ),
                  },
                  {
                    id: 'response-time',
                    header: t('Response time'),
                    className: 'w-32',
                    cellClassName: 'text-muted-foreground text-sm tabular-nums',
                    cell: (key) => {
                      const time = multiKeyTest.results.get(key.index)?.time
                      return time === undefined ? '-' : `${time.toFixed(2)} s`
                    },
                  },
                  {
                    id: 'tested-at',
                    header: t('Last tested'),
                    className: 'w-44',
                    cellClassName: 'text-muted-foreground text-sm',
                    cell: (key) => {
                      const testedAt = multiKeyTest.results.get(
                        key.index
                      )?.tested_at
                      return testedAt
                        ? formatKeyTimestamp(Math.floor(testedAt / 1000))
                        : '-'
                    },
                  },
                  {
                    id: 'actions',
                    header: t('Actions'),
                    className: 'text-right',
                    cell: (key) => (
                      <MultiKeyTableRowActions
                        keyIndex={key.index}
                        status={key.status}
                        temporaryDisabled={key.temporary_disabled}
                        canDelete={canEditSensitive}
                        testDisabled={!isTestSettingsValid || hasActiveTest}
                        hasTestResult={multiKeyTest.results.has(key.index)}
                        isTesting={multiKeyTest.testingKeys.has(key.index)}
                        onTest={(keyIndex) =>
                          void multiKeyTest.testKey(keyIndex)
                        }
                        onAction={confirm}
                      />
                    ),
                  },
                ]}
              />
            ) : (
              keyTableFallback
            )}
          </div>

          {/* Pagination */}
          {totalPages > 1 && (
            <div className='flex shrink-0 items-center justify-between'>
              <div className='text-muted-foreground text-sm'>
                {t('Page {{current}} of {{total}}', {
                  current: currentPage,
                  total: totalPages,
                })}
              </div>
              <div className='flex gap-2'>
                <Button
                  variant='outline'
                  size='sm'
                  onClick={() => handlePageChange(currentPage - 1)}
                  disabled={currentPage === 1 || isLoading}
                >
                  {t('Previous')}
                </Button>
                <Button
                  variant='outline'
                  size='sm'
                  onClick={() => handlePageChange(currentPage + 1)}
                  disabled={currentPage >= totalPages || isLoading}
                >
                  {t('Next')}
                </Button>
              </div>
            </div>
          )}
        </div>
      </Dialog>

      {/* Confirmation Dialog */}
      <ConfirmDialog
        open={confirmAction !== null}
        onOpenChange={(open) => !open && setConfirmAction(null)}
        title={t('Confirm Action')}
        desc={t(getMultiKeyConfirmMessage(confirmAction))}
        destructive={isDestructiveAction(confirmAction)}
        isLoading={isPerformingAction}
        handleConfirm={performAction}
      />
      <MultiKeyTestDetailsDialog
        result={detailsResult}
        onOpenChange={(detailsOpen) => !detailsOpen && setDetailsResult(null)}
      />
    </>
  )
}
