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
import type {
  ColumnDef,
  RowSelectionState,
  Table as TanStackTable,
} from '@tanstack/react-table'
import {
  Check,
  CheckCircle2,
  ChevronDown,
  Copy,
  Eye,
  Gauge,
  Loader2,
  RefreshCw,
  Settings,
  Trash2,
} from 'lucide-react'
import {
  type ChangeEvent,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  DataTableBulkActions as BulkActionsToolbar,
  DataTablePagination,
  DataTableView,
  useDataTable,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import {
  sideDrawerContentClassName,
  sideDrawerFooterClassName,
  sideDrawerFormClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard'
import { useIsMobile } from '@/hooks/use-mobile'
import { tryPrettyJson } from '@/lib/utils'

import { updateChannel } from '../../api'
import {
  CHANNEL_TEST_ENDPOINTS,
  channelTestEndpointSupportsStream,
  channelsQueryKeys,
  formatResponseTime,
  getChannelTestEndpointConfig,
  handleTestChannel,
  resolveChannelTestResponseKind,
  resolveChannelTestResultProtocol,
  resolveChannelTestStream,
} from '../../lib'
import {
  channelTestSampleMatches,
  type ChannelTestAttachment,
} from '../../lib/channel-test-image'
import {
  getSelectedChannelTestModels,
  getChannelTestModelsWithStatus,
} from '../../lib/channel-test-models'
import {
  DEFAULT_CHANNEL_TEST_PROMPT,
  MAX_CHANNEL_TEST_PROMPT_BYTES,
  getChannelTestPromptByteLength as getPromptByteLength,
  readChannelTestPrompt,
  readChannelTestStream,
  writeChannelTestPrompt,
  writeChannelTestStream,
} from '../../lib/channel-test-prompt'
import type {
  Channel,
  ChannelTestResponseDetails,
  GetChannelsResponse,
  SearchChannelsResponse,
} from '../../types'
import { useChannels } from '../channels-provider'
import { ChannelTestImageAttachment } from './channel-test-image-attachment'

type ChannelTestDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

type ChannelTestDialogContentProps = ChannelTestDialogProps & {
  currentRow: Channel
}

type ModelRow = {
  model: string
}

type TestStatus = 'idle' | 'testing' | 'success' | 'error'

type TestResult = {
  hasImage?: boolean
  sampleMatched?: boolean
  status: TestStatus
  responseTime?: number
  completedAt?: number
  error?: string
  errorCode?: string
  httpStatus?: number
  upstreamStatus?: number
  requestId?: string
  endpointType?: string
  effectiveEndpointType?: string
  isStream?: boolean
  details?: ChannelTestResponseDetails
}

type BatchProgress = {
  total: number
  completed: number
  success: number
  failed: number
}

type ChannelTestCachePatch = {
  responseTime: number
  testTime: number
}

type LatestChannelTestCachePatch = {
  patch: ChannelTestCachePatch
  completedAt: number
}

type ChannelListCache = GetChannelsResponse | SearchChannelsResponse

function createChannelTestCachePatch(
  responseTime?: number,
  completedAt = Date.now()
): ChannelTestCachePatch | undefined {
  if (typeof responseTime !== 'number' || !Number.isFinite(responseTime)) {
    return undefined
  }

  return {
    responseTime,
    testTime: Math.floor(completedAt / 1000),
  }
}

function getLatestChannelTestCachePatch(
  results: TestResult[]
): ChannelTestCachePatch | undefined {
  const latest = results.reduce<LatestChannelTestCachePatch | undefined>(
    (latestPatch, result) => {
      const completedAt = result.completedAt ?? 0
      const patch = createChannelTestCachePatch(
        result.responseTime,
        completedAt
      )
      if (!patch) return latestPatch
      if (!latestPatch || completedAt >= latestPatch.completedAt) {
        return { patch, completedAt }
      }
      return latestPatch
    },
    undefined
  )

  return latest?.patch
}

const endpointSelectContentClass = 'w-[460px] max-w-[calc(100vw-2rem)]'
const endpointSelectItemClass =
  'items-start py-2 [&_[data-slot=select-item-text]]:min-w-0 [&_[data-slot=select-item-text]]:shrink [&_[data-slot=select-item-text]]:whitespace-normal'

const MODEL_PRICE_ERROR_CODE = 'model_price_error'
const FAILURE_SUMMARY_MAX_LENGTH = 96
const BATCH_TEST_CONCURRENCY = 5
const BATCH_TEST_DELAY_MS = 100
type FailureStatusDisplay = {
  summary: string
  details?: string
}

function sleep(ms: number) {
  return new Promise<void>((resolve) => window.setTimeout(resolve, ms))
}

function normalizeInlineError(errorText: string) {
  return errorText.replaceAll(/\s+/g, ' ').trim()
}

function getFirstErrorLine(errorText: string) {
  return errorText
    .split(/\r?\n/)
    .map((line) => line.trim())
    .find(Boolean)
}

function truncateFailureSummary(summary: string) {
  if (summary.length <= FAILURE_SUMMARY_MAX_LENGTH) {
    return summary
  }

  return `${summary.slice(0, FAILURE_SUMMARY_MAX_LENGTH).trimEnd()}...`
}

function getFailureStatusDisplay({
  errorText,
  fallbackSummary,
  isModelPriceError,
  modelPriceSummary,
}: {
  errorText?: string
  fallbackSummary: string
  isModelPriceError: boolean
  modelPriceSummary: string
}): FailureStatusDisplay {
  const rawError = errorText?.trim()

  if (!rawError) {
    return { summary: fallbackSummary }
  }

  if (isModelPriceError) {
    return {
      summary: modelPriceSummary,
      details: rawError === modelPriceSummary ? undefined : rawError,
    }
  }

  const firstLine = getFirstErrorLine(rawError) ?? rawError
  const summary = truncateFailureSummary(normalizeInlineError(firstLine))
  const normalizedRawError = normalizeInlineError(rawError)

  return {
    summary,
    details: summary === normalizedRawError ? undefined : rawError,
  }
}

function getTestTableColumnClass(columnId: string) {
  switch (columnId) {
    case 'select':
      return 'w-10 min-w-10'
    case 'model':
      return 'w-auto min-w-48 whitespace-nowrap'
    case 'status':
      return 'w-28 min-w-28 whitespace-nowrap'
    case 'result':
      return 'w-80 min-w-80 max-w-80 whitespace-normal'
    case 'details':
      return 'w-24 min-w-24 whitespace-nowrap'
    case 'actions':
      return 'bg-popover w-px whitespace-nowrap'
    default:
      return undefined
  }
}

export function ChannelTestName({ name }: { name: string }) {
  return (
    <span title={name} className='min-w-0 truncate leading-normal'>
      {name}
    </span>
  )
}

export function ChannelTestDialog({
  open,
  onOpenChange,
}: ChannelTestDialogProps) {
  const { currentRow } = useChannels()

  if (!currentRow || !open) {
    return null
  }

  return (
    <ChannelTestDialogContent
      key={currentRow.id}
      open={open}
      onOpenChange={onOpenChange}
      currentRow={currentRow}
    />
  )
}

function ChannelTestDialogContent({
  open,
  onOpenChange,
  currentRow,
}: ChannelTestDialogContentProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const currentChannelId = currentRow.id
  const batchStopRequestedRef = useRef(false)
  const batchProgressToastIdRef = useRef<ReturnType<
    typeof toast.loading
  > | null>(null)
  const [endpointType, setEndpointType] = useState('auto')
  const [isStreamTest, setIsStreamTest] = useState(() =>
    readChannelTestStream(currentRow.id)
  )
  const [testPrompt, setTestPrompt] = useState(() =>
    readChannelTestPrompt(currentChannelId)
  )
  const [testImage, setTestImage] = useState<ChannelTestAttachment | null>(null)
  const [isReadingImage, setIsReadingImage] = useState(false)
  const [searchTerm, setSearchTerm] = useState('')
  const [testResults, setTestResults] = useState<Record<string, TestResult>>({})
  const [rowSelection, setRowSelection] = useState<RowSelectionState>({})
  const [testingModels, setTestingModels] = useState<Set<string>>(
    () => new Set()
  )
  const [isBatchTesting, setIsBatchTesting] = useState(false)
  const [isBatchStopRequested, setIsBatchStopRequested] = useState(false)
  const [batchProgress, setBatchProgress] = useState<BatchProgress | null>(null)
  const [removedModels, setRemovedModels] = useState<Set<string>>(
    () => new Set()
  )
  const [isDeleteFailedDialogOpen, setIsDeleteFailedDialogOpen] =
    useState(false)
  const [isDeletingFailed, setIsDeletingFailed] = useState(false)
  const [isRemoveSelectedDialogOpen, setIsRemoveSelectedDialogOpen] =
    useState(false)
  const [isRemovingSelected, setIsRemovingSelected] = useState(false)
  const [detailsModel, setDetailsModel] = useState<string | null>(null)
  const [pagination, setPagination] = useState({
    pageIndex: 0,
    pageSize: 30,
  })
  const endpointSelectItems = useMemo(
    () =>
      CHANNEL_TEST_ENDPOINTS.map((option) => ({
        value: option.value,
        label: t(option.label),
      })),
    [t]
  )

  const dismissBatchProgressToast = useCallback(() => {
    if (batchProgressToastIdRef.current === null) return

    toast.dismiss(batchProgressToastIdRef.current)
    batchProgressToastIdRef.current = null
  }, [])

  useEffect(() => {
    if (!batchProgress) {
      dismissBatchProgressToast()
      return
    }

    const title = isBatchStopRequested
      ? t('Stopping batch test...')
      : t('Batch testing models...')
    const completedText = t('{{completed}}/{{total}} completed', {
      completed: batchProgress.completed,
      total: batchProgress.total,
    })
    const resultText = t('{{success}} succeeded, {{failed}} failed', {
      success: batchProgress.success,
      failed: batchProgress.failed,
    })

    batchProgressToastIdRef.current = toast.loading(title, {
      id: batchProgressToastIdRef.current ?? undefined,
      description: `${completedText} · ${resultText}`,
    })
  }, [batchProgress, dismissBatchProgressToast, isBatchStopRequested, t])

  useEffect(() => dismissBatchProgressToast, [dismissBatchProgressToast])

  const resetState = useCallback(() => {
    batchStopRequestedRef.current = true
    setTestImage(null)
    setEndpointType('auto')
    setIsStreamTest(readChannelTestStream(currentChannelId))
    setSearchTerm('')
    setTestResults({})
    setRowSelection({})
    setTestingModels(() => new Set())
    setIsBatchTesting(false)
    setIsBatchStopRequested(false)
    setBatchProgress(null)
    setRemovedModels(() => new Set())
    setIsDeleteFailedDialogOpen(false)
    setIsDeletingFailed(false)
    setIsRemoveSelectedDialogOpen(false)
    setIsRemovingSelected(false)
    setDetailsModel(null)
    setPagination({ pageIndex: 0, pageSize: 30 })
  }, [currentChannelId])

  const streamDisabled = !channelTestEndpointSupportsStream(endpointType)
  const effectiveStreamTest = resolveChannelTestStream(
    isStreamTest,
    endpointType
  )
  const testPromptByteLength = useMemo(
    () => getPromptByteLength(testPrompt),
    [testPrompt]
  )
  const testPromptError = useMemo(() => {
    if (!testPrompt.trim()) {
      return t('Test prompt is required.')
    }
    if (testPromptByteLength > MAX_CHANNEL_TEST_PROMPT_BYTES) {
      return t('Test prompt must not exceed 16 KiB.')
    }
    return undefined
  }, [t, testPrompt, testPromptByteLength])
  const imageEndpointError =
    testImage && streamDisabled
      ? t('Image tests require a chat, Responses, Claude or Gemini endpoint.')
      : undefined
  const isTestPromptValid =
    testPromptError === undefined && !imageEndpointError && !isReadingImage

  const handleTestPromptChange = useCallback(
    (event: ChangeEvent<HTMLTextAreaElement>) => {
      const prompt = event.target.value
      setTestResults({})
      setDetailsModel(null)
      setTestPrompt(prompt)
      writeChannelTestPrompt(currentChannelId, prompt)
    },
    [currentChannelId]
  )

  const handleEndpointTypeChange = useCallback((value: string | null) => {
    if (value === null) return

    setTestResults({})
    setDetailsModel(null)
    setEndpointType(value)
  }, [])

  const handleSearchTermChange = useCallback(
    (event: ChangeEvent<HTMLInputElement>) => {
      setSearchTerm(event.target.value)
      setPagination((prev) =>
        prev.pageIndex === 0 ? prev : { ...prev, pageIndex: 0 }
      )
    },
    []
  )

  const modelsValue = currentRow.models
  const defaultTestModel = currentRow.test_model?.trim()

  const baseModels = useMemo(() => {
    if (!modelsValue) return []
    return modelsValue
      .split(',')
      .map((model) => model.trim())
      .filter(Boolean)
  }, [modelsValue])

  const models = useMemo(
    () => baseModels.filter((model) => !removedModels.has(model)),
    [baseModels, removedModels]
  )

  const successModels = useMemo(
    () => getChannelTestModelsWithStatus(models, testResults, 'success'),
    [models, testResults]
  )

  const failedModels = useMemo(
    () => getChannelTestModelsWithStatus(models, testResults, 'error'),
    [models, testResults]
  )

  const selectedModels = useMemo(
    () => getSelectedChannelTestModels(models, rowSelection),
    [models, rowSelection]
  )

  const filteredModels = useMemo(() => {
    if (!searchTerm) return models
    const keyword = searchTerm.toLowerCase()
    return models.filter((model) => model.toLowerCase().includes(keyword))
  }, [models, searchTerm])

  const tableData = useMemo<ModelRow[]>(
    () => filteredModels.map((model) => ({ model })),
    [filteredModels]
  )

  const markModelTesting = useCallback((key: string, isTesting: boolean) => {
    setTestingModels((prev) => {
      const next = new Set(prev)
      if (isTesting) {
        next.add(key)
      } else {
        next.delete(key)
      }
      return next
    })
  }, [])

  const updateTestResult = useCallback((key: string, result: TestResult) => {
    setDetailsModel((current) => (current === key ? null : current))
    setTestResults((prev) => ({
      ...prev,
      [key]: result,
    }))
  }, [])

  const updateChannelTestCache = useCallback(
    (patch?: ChannelTestCachePatch) => {
      if (!patch) return

      queryClient.setQueriesData<ChannelListCache>(
        { queryKey: channelsQueryKeys.lists() },
        (oldData) => {
          const data = oldData?.data
          if (!oldData || !data?.items.length) return oldData

          let changed = false
          const nextItems = data.items.map((channel) => {
            if (channel.id !== currentChannelId) return channel

            changed = true
            return {
              ...channel,
              response_time: patch.responseTime,
              test_time: patch.testTime,
            }
          })

          if (!changed) return oldData

          return {
            ...oldData,
            data: {
              ...data,
              items: nextItems,
            },
          }
        }
      )
    },
    [currentChannelId, queryClient]
  )

  const refreshChannelLists = useCallback(
    (patch?: ChannelTestCachePatch) => {
      updateChannelTestCache(patch)
      void queryClient
        .invalidateQueries({ queryKey: channelsQueryKeys.lists() })
        .then(() => updateChannelTestCache(patch))
        .catch(() => undefined)
    },
    [queryClient, updateChannelTestCache]
  )

  const testSingleModel = useCallback(
    async (
      model: string,
      silent = false,
      refreshList = true,
      prompt = testPrompt,
      image = testImage
    ): Promise<TestResult | undefined> => {
      if (
        !currentRow ||
        !prompt.trim() ||
        getPromptByteLength(prompt) > MAX_CHANNEL_TEST_PROMPT_BYTES
      ) {
        return
      }

      markModelTesting(model, true)
      updateTestResult(model, { status: 'testing' })
      let finalResult: TestResult | undefined
      const resultEndpointType = endpointType
      const resultIsStream = effectiveStreamTest

      try {
        const outcome = await handleTestChannel(currentRow.id, {
          channelName: currentRow.name,
          testModel: model,
          endpointType: endpointType === 'auto' ? undefined : endpointType,
          stream: effectiveStreamTest || undefined,
          userPrompt: prompt,
          images: image
            ? [{ mime_type: image.mime_type, data: image.data }]
            : undefined,
          silent,
        })
        const resultProtocol = resolveChannelTestResultProtocol(
          resultIsStream,
          outcome.details
        )
        finalResult = {
          hasImage: !!image,
          sampleMatched: image
            ? channelTestSampleMatches(image, outcome.details?.content ?? '')
            : false,
          status: outcome.success ? 'success' : 'error',
          responseTime: outcome.responseTime,
          completedAt: Date.now(),
          error: outcome.error,
          errorCode: outcome.errorCode,
          httpStatus: outcome.httpStatus,
          upstreamStatus: outcome.upstreamStatus,
          requestId: outcome.requestId,
          endpointType: resultEndpointType,
          effectiveEndpointType: resultProtocol.effectiveEndpointType,
          isStream: resultProtocol.stream,
          details: outcome.details,
        }
        updateTestResult(model, finalResult)
      } catch (error: unknown) {
        finalResult = {
          status: 'error',
          completedAt: Date.now(),
          error: error instanceof Error ? error.message : t('Test failed'),
          endpointType: resultEndpointType,
          isStream: resultIsStream,
        }
        updateTestResult(model, finalResult)
      } finally {
        markModelTesting(model, false)
        if (refreshList) {
          refreshChannelLists(
            createChannelTestCachePatch(
              finalResult?.responseTime,
              finalResult?.completedAt
            )
          )
        }
      }
      return finalResult
    },
    [
      currentRow,
      endpointType,
      effectiveStreamTest,
      markModelTesting,
      refreshChannelLists,
      t,
      testPrompt,
      testImage,
      updateTestResult,
    ]
  )

  const handleStopBatchTest = useCallback(() => {
    if (!isBatchTesting || isBatchStopRequested) return

    batchStopRequestedRef.current = true
    setIsBatchStopRequested(true)
  }, [isBatchStopRequested, isBatchTesting])

  const handleBatchTest = useCallback(
    async (modelsToTest: string[]) => {
      const uniqueModels = [
        ...new Set(modelsToTest.map((model) => model.trim()).filter(Boolean)),
      ]
      if (!uniqueModels.length) return

      const imageSnapshot = testImage
      const promptSnapshot = testPrompt
      if (
        !promptSnapshot.trim() ||
        getPromptByteLength(promptSnapshot) > MAX_CHANNEL_TEST_PROMPT_BYTES
      ) {
        return
      }

      batchStopRequestedRef.current = false
      setIsBatchTesting(true)
      setIsBatchStopRequested(false)
      setBatchProgress({
        total: uniqueModels.length,
        completed: 0,
        success: 0,
        failed: 0,
      })

      let resultPatch: ChannelTestCachePatch | undefined
      const results: TestResult[] = []
      let completedCount = 0
      let successCount = 0
      let failedCount = 0

      try {
        const createFallbackResult = (error?: unknown): TestResult => ({
          status: 'error',
          completedAt: Date.now(),
          error: error instanceof Error ? error.message : t('Test failed'),
          endpointType,
          isStream: effectiveStreamTest,
        })

        const recordBatchResult = (result: TestResult) => {
          results.push(result)
          completedCount += 1
          if (result.status === 'success') {
            successCount += 1
          }
          failedCount = completedCount - successCount

          setBatchProgress({
            total: uniqueModels.length,
            completed: completedCount,
            success: successCount,
            failed: failedCount,
          })
        }

        for (
          let startIndex = 0;
          startIndex < uniqueModels.length;
          startIndex += BATCH_TEST_CONCURRENCY
        ) {
          if (batchStopRequestedRef.current) {
            break
          }

          const batch = uniqueModels.slice(
            startIndex,
            startIndex + BATCH_TEST_CONCURRENCY
          )
          const batchPromises = batch.map(async (modelName) => {
            try {
              const result = await testSingleModel(
                modelName,
                true,
                false,
                promptSnapshot,
                imageSnapshot
              )
              const finalResult = result ?? createFallbackResult()
              if (!result) {
                updateTestResult(modelName, finalResult)
              }
              recordBatchResult(finalResult)
              return finalResult
            } catch (error: unknown) {
              const fallbackResult = createFallbackResult(error)
              updateTestResult(modelName, fallbackResult)
              recordBatchResult(fallbackResult)
              return fallbackResult
            }
          })

          await Promise.allSettled(batchPromises)

          if (
            batchStopRequestedRef.current ||
            startIndex + BATCH_TEST_CONCURRENCY >= uniqueModels.length
          ) {
            break
          }

          await sleep(BATCH_TEST_DELAY_MS)
        }

        resultPatch = getLatestChannelTestCachePatch(results)
        const stopped =
          batchStopRequestedRef.current && completedCount < uniqueModels.length

        dismissBatchProgressToast()
        if (stopped) {
          toast.info(
            t(
              'Batch test stopped: {{completed}}/{{total}} completed, {{success}} succeeded, {{failed}} failed',
              {
                completed: completedCount,
                total: uniqueModels.length,
                success: successCount,
                failed: failedCount,
              }
            )
          )
        } else if (failedCount > 0) {
          toast.error(
            t(
              'Batch test completed: {{success}} succeeded, {{failed}} failed',
              {
                success: successCount,
                failed: failedCount,
              }
            )
          )
        } else {
          toast.success(
            t('Batch test completed: {{count}} succeeded', {
              count: successCount,
            })
          )
        }
      } finally {
        batchStopRequestedRef.current = false
        setIsBatchTesting(false)
        setIsBatchStopRequested(false)
        setBatchProgress(null)
        setRowSelection({})
        refreshChannelLists(resultPatch)
      }
    },
    [
      dismissBatchProgressToast,
      effectiveStreamTest,
      endpointType,
      refreshChannelLists,
      t,
      testImage,
      testPrompt,
      testSingleModel,
      updateTestResult,
    ]
  )

  const handleSelectSuccessfulModels = useCallback(() => {
    setRowSelection(() => {
      const next: RowSelectionState = {}
      for (const model of successModels) {
        next[model] = true
      }
      return next
    })
  }, [successModels])

  /** Retries every model that currently has a failed test result. */
  const handleTestFailedModels = useCallback(() => {
    void handleBatchTest(failedModels)
  }, [failedModels, handleBatchTest])

  /** Selects every failed result, including models on another page or hidden by search. */
  const handleSelectFailedModels = useCallback(() => {
    setRowSelection(() => {
      const next: RowSelectionState = {}
      for (const model of failedModels) {
        next[model] = true
      }
      return next
    })
  }, [failedModels])

  /** Persists a model removal and synchronizes every local selection/result view. */
  const removeModelsFromChannel = useCallback(
    async (
      modelsToRemove: string[],
      successMessage: string,
      failureMessage: string
    ) => {
      const modelsToRemoveSet = new Set(modelsToRemove)
      const removed = models.filter((model) => modelsToRemoveSet.has(model))
      if (!removed.length) return false

      const remaining = models.filter((model) => !modelsToRemoveSet.has(model))

      try {
        const response = await updateChannel(currentRow.id, {
          models: remaining.join(','),
        })
        if (response.success) {
          setRemovedModels((prev) => {
            const next = new Set(prev)
            for (const model of removed) next.add(model)
            return next
          })
          setTestResults((prev) => {
            const next = { ...prev }
            for (const model of removed) delete next[model]
            return next
          })
          setRowSelection((prev) => {
            const next = { ...prev }
            for (const model of removed) delete next[model]
            return next
          })
          toast.success(t(successMessage, { count: removed.length }))
          refreshChannelLists()
          return true
        } else {
          toast.error(response.message || t(failureMessage))
        }
      } catch (error: unknown) {
        toast.error(error instanceof Error ? error.message : t(failureMessage))
      }
      return false
    },
    [currentRow.id, models, refreshChannelLists, t]
  )

  /** Keeps the existing failed-only removal shortcut on the shared persistence path. */
  const handleDeleteFailedModels = useCallback(async () => {
    if (!failedModels.length) {
      setIsDeleteFailedDialogOpen(false)
      return
    }

    setIsDeletingFailed(true)
    try {
      const removed = await removeModelsFromChannel(
        failedModels,
        'Deleted {{count}} failed models',
        'Failed to delete failed models'
      )
      if (removed) {
        setIsDeleteFailedDialogOpen(false)
      }
    } finally {
      setIsDeletingFailed(false)
    }
  }, [failedModels, removeModelsFromChannel])

  /** Removes the confirmed full selection, regardless of the current page or filter. */
  const handleConfirmRemoveSelected = useCallback(async () => {
    if (!selectedModels.length) {
      setIsRemoveSelectedDialogOpen(false)
      return
    }

    setIsRemovingSelected(true)
    try {
      const removed = await removeModelsFromChannel(
        selectedModels,
        'Removed {{count}} selected models',
        'Failed to remove selected models'
      )
      if (removed) {
        setIsRemoveSelectedDialogOpen(false)
      }
    } finally {
      setIsRemovingSelected(false)
    }
  }, [removeModelsFromChannel, selectedModels])

  const handleClose = useCallback(() => {
    resetState()
    onOpenChange(false)
  }, [onOpenChange, resetState])

  const handleDialogOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen) {
        handleClose()
      }
    },
    [handleClose]
  )

  const isAnyTesting =
    testingModels.size > 0 || isBatchTesting || isReadingImage
  const isFilteringModels = searchTerm.trim().length > 0
  const testAllButtonLabel = isFilteringModels
    ? t('Test {{count}} matching models', { count: filteredModels.length })
    : t('Test all {{count}} models', { count: filteredModels.length })

  const columns = useMemo<ColumnDef<ModelRow>[]>(
    () => [
      {
        id: 'select',
        header: ({ table }) => (
          <Checkbox
            checked={table.getIsAllRowsSelected()}
            indeterminate={
              table.getIsSomeRowsSelected() && !table.getIsAllRowsSelected()
            }
            onCheckedChange={(value) => table.toggleAllRowsSelected(!!value)}
            aria-label={t('Select all models')}
          />
        ),
        cell: ({ row }) => (
          <Checkbox
            checked={row.getIsSelected()}
            onCheckedChange={(value) => row.toggleSelected(!!value)}
            aria-label={t('Select model {{model}}', {
              model: row.original.model,
            })}
          />
        ),
        enableSorting: false,
        enableHiding: false,
        size: 40,
      },
      {
        accessorKey: 'model',
        header: t('Model'),
        cell: ({ row }) => {
          const model = row.original.model
          const isDefault = defaultTestModel === model

          return (
            <div className='flex w-max items-center gap-2 whitespace-nowrap'>
              <span className='font-medium whitespace-nowrap' title={model}>
                {model}
              </span>
              {isDefault && (
                <StatusBadge
                  label={t('Default')}
                  variant='info'
                  size='sm'
                  copyable={false}
                />
              )}
            </div>
          )
        },
      },
      {
        id: 'status',
        header: t('Status'),
        cell: ({ row }) => {
          const model = row.original.model
          const result = testResults[model]
          return <TestStatusCell result={result} />
        },
        enableSorting: false,
        size: 112,
      },
      {
        id: 'result',
        header: t('Result'),
        cell: ({ row }) => {
          const model = row.original.model
          const result = testResults[model]
          return <TestResultCell result={result} />
        },
        enableSorting: false,
        size: 320,
      },
      {
        id: 'details',
        header: t('Details'),
        cell: ({ row }) => {
          const model = row.original.model
          return (
            <TestDetailsCell
              result={testResults[model]}
              onOpen={() => setDetailsModel(model)}
            />
          )
        },
        enableSorting: false,
        size: 96,
      },
      {
        id: 'actions',
        header: t('Actions'),
        cell: ({ row }) => {
          const model = row.original.model
          const isTestingModel = testingModels.has(model)

          return (
            <Tooltip>
              <TooltipTrigger
                render={
                  <Button
                    variant='ghost'
                    size='icon-sm'
                    onClick={() => testSingleModel(model)}
                    disabled={
                      isTestingModel || isBatchTesting || !isTestPromptValid
                    }
                    aria-label={t('Test Connection')}
                  />
                }
              >
                {isTestingModel ? (
                  <Loader2 className='size-4 animate-spin' />
                ) : (
                  <Gauge className='size-4' />
                )}
              </TooltipTrigger>
              <TooltipContent>{t('Test Connection')}</TooltipContent>
            </Tooltip>
          )
        },
        enableSorting: false,
      },
    ],
    [
      defaultTestModel,
      isBatchTesting,
      isTestPromptValid,
      t,
      testResults,
      testingModels,
      testSingleModel,
    ]
  )

  const { table } = useDataTable({
    data: tableData,
    columns,
    rowSelection,
    pagination,
    enableRowSelection: true,
    getRowId: (row) => row.model,
    onRowSelectionChange: setRowSelection,
    onPaginationChange: setPagination,
    withFilteredRowModel: false,
    withSortedRowModel: false,
    withFacetedRowModel: false,
  })

  return (
    <>
      <Dialog
        open={open}
        onOpenChange={handleDialogOpenChange}
        title={
          <span className='inline-flex max-w-full min-w-0 items-center gap-1.5'>
            <span className='shrink-0'>{t('Test Channel Connection')}:</span>
            <ChannelTestName name={currentRow.name} />
          </span>
        }
        contentClassName='max-h-[90vh] overflow-hidden sm:max-w-5xl'
        contentHeight='auto'
        bodyClassName='space-y-4'
        footer={
          <Button variant='outline' onClick={handleClose}>
            {t('Close')}
          </Button>
        }
      >
        <div className='max-h-[78vh] space-y-4 overflow-y-auto py-4 pr-1'>
          <div className='grid gap-2'>
            <Label htmlFor='channel-test-prompt'>{t('Test Prompt')}</Label>
            <Textarea
              id='channel-test-prompt'
              value={testPrompt}
              onChange={handleTestPromptChange}
              rows={3}
              maxLength={MAX_CHANNEL_TEST_PROMPT_BYTES}
              disabled={isAnyTesting}
              aria-invalid={Boolean(testPromptError)}
            />
            {testPromptError ? (
              <p className='text-destructive text-xs'>{testPromptError}</p>
            ) : (
              <p className='text-muted-foreground text-xs'>
                {t(
                  'Testing sends a real upstream request and may incur provider charges. Custom prompts use a maximum output of 1024 tokens.'
                )}
              </p>
            )}
          </div>

          <ChannelTestImageAttachment
            value={testImage}
            disabled={isAnyTesting}
            onReadingChange={setIsReadingImage}
            onChange={(image) => {
              setTestImage(image)
              setTestResults({})
              setDetailsModel(null)
            }}
            onSamplePrompt={() => {
              if (
                testPrompt.trim() &&
                testPrompt !== DEFAULT_CHANNEL_TEST_PROMPT
              ) {
                return
              }
              const prompt =
                'Describe the colors and shapes in the image and read its code. Reply in English.'
              setTestPrompt(prompt)
              writeChannelTestPrompt(currentChannelId, prompt)
            }}
          />
          {imageEndpointError && (
            <p role='alert' className='text-destructive text-xs'>
              {imageEndpointError}
            </p>
          )}

          <div className='grid gap-4 md:grid-cols-2'>
            <div className='grid gap-2'>
              <Label htmlFor='endpoint-type'>{t('Endpoint Type')}</Label>
              <Select
                items={endpointSelectItems}
                value={endpointType}
                disabled={isAnyTesting}
                onValueChange={handleEndpointTypeChange}
              >
                <SelectTrigger id='endpoint-type' className='w-full min-w-0'>
                  <SelectValue
                    className='min-w-0 truncate'
                    placeholder={t('Auto detect (default)')}
                  />
                </SelectTrigger>
                <SelectContent
                  alignItemWithTrigger={false}
                  className={endpointSelectContentClass}
                >
                  <SelectGroup>
                    {endpointSelectItems.map((option) => (
                      <SelectItem
                        key={option.value}
                        value={option.value}
                        className={endpointSelectItemClass}
                      >
                        <span className='min-w-0 leading-snug break-words whitespace-normal'>
                          {option.label}
                        </span>
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
              <p className='text-muted-foreground text-xs'>
                {t(
                  'Override the endpoint used for testing. Leave empty to auto detect.'
                )}
              </p>
            </div>
            <div className='grid gap-2'>
              <Label htmlFor='stream-toggle'>{t('Stream Mode')}</Label>
              <div className='flex items-center gap-2'>
                <Switch
                  id='stream-toggle'
                  checked={effectiveStreamTest}
                  onCheckedChange={(value) => {
                    setIsStreamTest(value)
                    writeChannelTestStream(currentRow.id, value)
                    setTestResults({})
                    setDetailsModel(null)
                  }}
                  disabled={streamDisabled || isAnyTesting}
                />
                <span className='text-sm'>
                  {effectiveStreamTest ? t('Enabled') : t('Disabled')}
                </span>
              </div>
              <p className='text-muted-foreground text-xs'>
                {t('Enable streaming mode for the test request.')}{' '}
                {t('Channel tests have a 100-second total timeout.')}
              </p>
            </div>
          </div>

          <div className='space-y-3 max-sm:has-[div[role="toolbar"]]:pb-16'>
            <div className='flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between'>
              <div className='min-w-0 space-y-2'>
                <p className='text-sm font-medium'>{t('Channel models')}</p>
                <p className='text-muted-foreground text-xs'>
                  {t('Select models to run batch tests.')}
                </p>
                <div className='flex flex-wrap items-center gap-2'>
                  {isBatchTesting ? (
                    <Button
                      variant='outline'
                      size='sm'
                      onClick={handleStopBatchTest}
                      disabled={isBatchStopRequested}
                    >
                      {isBatchStopRequested
                        ? t('Stopping...')
                        : t('Stop testing')}
                    </Button>
                  ) : (
                    <>
                      <Button
                        size='sm'
                        onClick={() => handleBatchTest(filteredModels)}
                        disabled={
                          isAnyTesting ||
                          !isTestPromptValid ||
                          filteredModels.length === 0
                        }
                      >
                        {testAllButtonLabel}
                      </Button>
                      {failedModels.length > 0 && (
                        <Button
                          variant='outline'
                          size='sm'
                          onClick={handleTestFailedModels}
                          disabled={
                            isAnyTesting ||
                            !isTestPromptValid ||
                            isDeletingFailed ||
                            isRemovingSelected
                          }
                        >
                          <RefreshCw data-icon='inline-start' />
                          {t('Test failed models ({{count}})', {
                            count: failedModels.length,
                          })}
                        </Button>
                      )}
                      {successModels.length > 0 && (
                        <Button
                          variant='outline'
                          size='sm'
                          onClick={handleSelectSuccessfulModels}
                          disabled={
                            isAnyTesting ||
                            isDeletingFailed ||
                            isRemovingSelected
                          }
                        >
                          <CheckCircle2 data-icon='inline-start' />
                          {t('Select successful models ({{count}})', {
                            count: successModels.length,
                          })}
                        </Button>
                      )}
                      {failedModels.length > 0 && (
                        <Button
                          variant='outline'
                          size='sm'
                          onClick={handleSelectFailedModels}
                          disabled={
                            isAnyTesting ||
                            isDeletingFailed ||
                            isRemovingSelected
                          }
                        >
                          <CheckCircle2 data-icon='inline-start' />
                          {t('Select failed models ({{count}})', {
                            count: failedModels.length,
                          })}
                        </Button>
                      )}
                      {failedModels.length > 0 && (
                        <Button
                          variant='outline'
                          size='sm'
                          onClick={() => setIsDeleteFailedDialogOpen(true)}
                          disabled={
                            isAnyTesting ||
                            isDeletingFailed ||
                            isRemovingSelected
                          }
                        >
                          <Trash2 data-icon='inline-start' />
                          {t('Delete failed models ({{count}})', {
                            count: failedModels.length,
                          })}
                        </Button>
                      )}
                    </>
                  )}
                </div>
              </div>
              <div className='flex flex-col gap-2 sm:flex-row sm:items-center'>
                <Input
                  placeholder={t('Filter models...')}
                  value={searchTerm}
                  onChange={handleSearchTermChange}
                  className='sm:w-64'
                />
              </div>
            </div>

            <div className='space-y-3'>
              <DataTableView
                table={table}
                containerClassName='rounded-md'
                containerProps={{
                  role: 'region',
                  'aria-label': t('Channel models'),
                }}
                tableContainerClassName='max-h-90 overflow-auto **:data-[slot=table-container]:overflow-visible'
                tableClassName='w-max min-w-full table-auto'
                pinnedColumns={[
                  {
                    columnId: 'actions',
                    side: 'right',
                    cellClassName: 'bg-popover',
                  },
                ]}
                colgroup={
                  <colgroup>
                    <col className='w-10 min-w-10' />
                    <col className='w-auto' />
                    <col className='w-28' />
                    <col className='w-80' />
                    <col className='w-24' />
                    <col className='w-px' />
                  </colgroup>
                }
                getColumnClassName={(columnId) =>
                  getTestTableColumnClass(columnId)
                }
                emptyContent={
                  models.length
                    ? t('No models matched your search.')
                    : t('This channel has no configured models.')
                }
                emptyCellClassName='text-muted-foreground h-16 text-center text-sm'
              />

              <DataTablePagination table={table} />
            </div>

            <TestModelsBulkActions
              table={table}
              selectedModels={selectedModels}
              disabled={isAnyTesting || isRemovingSelected || isDeletingFailed}
              onRemoveSelected={() => setIsRemoveSelectedDialogOpen(true)}
            />
          </div>
        </div>
      </Dialog>
      <ConfirmDialog
        open={isDeleteFailedDialogOpen}
        onOpenChange={setIsDeleteFailedDialogOpen}
        title={t('Delete failed models')}
        desc={t(
          'This removes {{count}} failed models from this channel. This action cannot be undone.',
          { count: failedModels.length }
        )}
        destructive
        isLoading={isDeletingFailed}
        confirmText={t('Delete')}
        handleConfirm={handleDeleteFailedModels}
      />
      <ConfirmDialog
        open={isRemoveSelectedDialogOpen}
        onOpenChange={setIsRemoveSelectedDialogOpen}
        title={t('Remove selected models')}
        desc={t(
          'This removes {{count}} selected models from this channel. This action cannot be undone.',
          { count: selectedModels.length }
        )}
        destructive
        isLoading={isRemovingSelected}
        confirmText={t('Remove')}
        handleConfirm={handleConfirmRemoveSelected}
      />
      <TestDetailsSheet
        model={detailsModel}
        result={detailsModel ? testResults[detailsModel] : undefined}
        onOpenChange={(sheetOpen) => {
          if (!sheetOpen) {
            setDetailsModel(null)
          }
        }}
      />
    </>
  )
}

function TestStatusCell({ result }: { result?: TestResult }) {
  const { t } = useTranslation()

  if (!result || result.status === 'idle') {
    return (
      <StatusBadge label={t('Not tested')} variant='neutral' copyable={false} />
    )
  }

  if (result.status === 'testing') {
    return (
      <StatusBadge variant='info' copyable={false}>
        <Loader2 className='size-3.5 shrink-0 animate-spin' />
        <span className='min-w-0 truncate leading-normal'>
          {t('Testing...')}
        </span>
      </StatusBadge>
    )
  }

  if (result.status === 'success') {
    return (
      <StatusBadge label={t('Success')} variant='success' copyable={false} />
    )
  }

  return <StatusBadge label={t('Failed')} variant='danger' copyable={false} />
}

function TestResultCell({ result }: { result?: TestResult }) {
  const { t } = useTranslation()

  if (!result || result.status === 'idle') {
    return <span className='text-muted-foreground text-sm'>-</span>
  }

  if (result.status === 'testing') {
    return (
      <div className='text-muted-foreground flex min-w-0 items-center gap-2 text-sm'>
        <Loader2 className='size-4 shrink-0 animate-spin' />
        <span className='truncate'>{t('Testing...')}</span>
      </div>
    )
  }

  if (result.status === 'success') {
    return typeof result.responseTime === 'number' ? (
      <div className='text-muted-foreground space-y-1 text-sm'>
        <span>{formatResponseTime(result.responseTime, t)}</span>
        {result.hasImage && (
          <p className='text-xs'>
            {result.sampleMatched
              ? t('Sample check passed')
              : t('Review image response')}
          </p>
        )}
      </div>
    ) : (
      <span className='text-muted-foreground text-sm'>-</span>
    )
  }

  return <FailureResultContent result={result} />
}

function upstreamTestStatus(result: TestResult) {
  if (!result.httpStatus) return ''
  const http = `HTTP ${result.httpStatus}`
  return result.upstreamStatus ? `${http} · SSE ${result.upstreamStatus}` : http
}

export function FailureResultContent({ result }: { result: TestResult }) {
  const { t } = useTranslation()
  const errorText = result.error?.trim()
  const isModelPriceError = result.errorCode === MODEL_PRICE_ERROR_CODE
  const modelPriceSummary = t(
    'Model price is not configured. Please complete model pricing in settings.'
  )
  const { summary } = getFailureStatusDisplay({
    errorText,
    fallbackSummary: t('Test failed'),
    isModelPriceError,
    modelPriceSummary,
  })

  return (
    <div className='flex min-w-0 items-center gap-2 text-xs whitespace-normal'>
      <p className='text-muted-foreground line-clamp-2 min-w-0 flex-1 leading-snug wrap-break-word'>
        {result.httpStatus && (
          <span className='font-medium'>{upstreamTestStatus(result)} · </span>
        )}
        {summary}
      </p>
      <div className='flex shrink-0 flex-wrap items-center justify-end gap-1.5'>
        {isModelPriceError && (
          <Button
            variant='outline'
            size='sm'
            className='h-7 w-fit px-2 text-xs'
            onClick={() =>
              window.open('/system-settings/billing/model-pricing', '_blank')
            }
          >
            <Settings className='mr-1 h-3 w-3 shrink-0' />
            {t('Go to Settings')}
          </Button>
        )}
      </div>
    </div>
  )
}

function TestDetailsCell({
  result,
  onOpen,
}: {
  result?: TestResult
  onOpen: () => void
}) {
  const { t } = useTranslation()
  if (!result || result.status === 'idle' || result.status === 'testing') {
    return <span className='text-muted-foreground text-sm'>-</span>
  }

  return (
    <Button
      variant='ghost'
      size='sm'
      className='h-7 w-fit px-2 text-xs'
      aria-haspopup='dialog'
      onClick={onOpen}
    >
      <Eye className='mr-1 h-3.5 w-3.5 shrink-0' />
      {t('View')}
    </Button>
  )
}

function TestDetailsSheet({
  model,
  result,
  onOpenChange,
}: {
  model: string | null
  result?: TestResult
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const { copiedText, copyToClipboard } = useCopyToClipboard({ notify: false })
  const isCompleted = result?.status === 'success' || result?.status === 'error'
  const selectedEndpointType = result?.endpointType ?? 'auto'
  const endpointOption = getChannelTestEndpointConfig(selectedEndpointType)
  const endpointLabel = endpointOption
    ? t(endpointOption.label)
    : (result?.endpointType ?? t('Auto detect (default)'))
  const effectiveEndpointType =
    result?.effectiveEndpointType ?? result?.details?.effective_endpoint_type
  const effectiveEndpointOption = getChannelTestEndpointConfig(
    effectiveEndpointType
  )
  const effectiveEndpointLabel = effectiveEndpointOption
    ? t(effectiveEndpointOption.label)
    : effectiveEndpointType
  const showEffectiveEndpoint = Boolean(
    effectiveEndpointType &&
    (selectedEndpointType === 'auto' ||
      effectiveEndpointType !== selectedEndpointType)
  )
  const isStructuredResponse =
    resolveChannelTestResponseKind(
      effectiveEndpointType,
      selectedEndpointType
    ) === 'structured'
  const statusLabel = result?.status === 'success' ? t('Success') : t('Failed')
  const responseTime =
    typeof result?.responseTime === 'number'
      ? formatResponseTime(result.responseTime, t)
      : '-'
  const content = result?.details?.content ?? ''
  const reasoningContent = result?.details?.reasoning_content ?? ''
  const rawResponse = result?.details?.raw_response ?? ''
  const upstreamProtocol = result?.details?.upstream_endpoint_type
  const upstreamOption = getChannelTestEndpointConfig(upstreamProtocol)
  const upstreamProtocolLabel = upstreamOption
    ? t(upstreamOption.label)
    : upstreamProtocol
  const upstreamModel = result?.details?.upstream_model
  const systemPrompt = result?.details?.system_prompt
  const promptSources: Record<string, string> = {
    global_model_requested: t('Global model system prompts'),
    global_model_attempt: t('Global model system prompts'),
    model_requested: t('Model-specific prompt'),
    model_attempt: t('Model-specific prompt'),
    channel_default: t('Channel default prompt'),
  }
  const promptBypasses: Record<string, string> = {
    not_matched: t('No matching system prompt'),
    pass_through: t(
      'Request body passthrough is enabled, so system prompts are not injected.'
    ),
    client_system_prompt: t('Client system prompt preserved'),
  }
  const promptStatus = systemPrompt?.applied
    ? t('System prompt injected')
    : t('System prompt not injected')
  const promptDescription = systemPrompt?.bypass_reason
    ? (promptBypasses[systemPrompt.bypass_reason] ?? systemPrompt.bypass_reason)
    : [
        promptSources[systemPrompt?.source ?? ''] ?? systemPrompt?.source,
        systemPrompt?.matched_model,
      ]
        .filter(Boolean)
        .join(' · ')
  const failureDisplay = getFailureStatusDisplay({
    errorText: result?.error?.trim(),
    fallbackSummary: t('Test failed'),
    isModelPriceError: result?.errorCode === MODEL_PRICE_ERROR_CODE,
    modelPriceSummary: t(
      'Model price is not configured. Please complete model pricing in settings.'
    ),
  })
  const formattedRawResponse = useMemo(
    () => tryPrettyJson(rawResponse),
    [rawResponse]
  )
  const copyText = useMemo(() => {
    if (!model || !result) return ''

    const sections = [
      `${t('Model')}: ${model}`,
      `${t('Status')}: ${statusLabel}`,
      `${t('Response Time')}: ${responseTime}`,
      `${t('Endpoint Type')}: ${endpointLabel}`,
      `${t('Stream Mode')}: ${result.isStream ? t('Streaming') : t('Non-streaming')}`,
    ]
    if (result.error) {
      sections.push(`${t('Error')}:\n${result.error}`)
    }
    if (result.httpStatus) sections.push(upstreamTestStatus(result))
    if (result.requestId) {
      sections.push(`${t('Request ID')}: ${result.requestId}`)
    }
    if (result.errorCode) {
      sections.push(`${t('Error Code')}: ${result.errorCode}`)
    }
    if (showEffectiveEndpoint && effectiveEndpointLabel) {
      sections.push(`${t('Test protocol')}: ${effectiveEndpointLabel}`)
    }
    if (upstreamProtocolLabel) {
      sections.push(`${t('Upstream protocol')}: ${upstreamProtocolLabel}`)
    }
    if (upstreamModel) {
      sections.push(`${t('Upstream Model')}: ${upstreamModel}`)
    }
    if (systemPrompt) {
      sections.push(
        `${t('System Prompt')}: ${promptStatus} · ${promptDescription}`
      )
    }
    if (!isStructuredResponse && reasoningContent) {
      sections.push(`${t('Reasoning Content')}:\n${reasoningContent}`)
    }
    if (!isStructuredResponse && content) {
      sections.push(`${t('Response Content')}:\n${content}`)
    }
    if (rawResponse) {
      const rawResponseLabel = isStructuredResponse
        ? t('Structured Response')
        : t('Full Response')
      sections.push(`${rawResponseLabel}:\n${rawResponse}`)
    }
    return sections.join('\n\n')
  }, [
    content,
    effectiveEndpointLabel,
    endpointLabel,
    isStructuredResponse,
    model,
    rawResponse,
    reasoningContent,
    responseTime,
    result,
    showEffectiveEndpoint,
    statusLabel,
    t,
    upstreamProtocolLabel,
    upstreamModel,
    systemPrompt,
    promptStatus,
    promptDescription,
  ])

  return (
    <Sheet open={Boolean(model && isCompleted)} onOpenChange={onOpenChange}>
      <SheetContent
        side={isMobile ? 'bottom' : 'right'}
        className={
          isMobile
            ? sideDrawerContentClassName('h-auto max-h-[85dvh] rounded-t-xl')
            : sideDrawerContentClassName('sm:max-w-xl')
        }
      >
        {model && result && isCompleted && (
          <>
            <SheetHeader className={sideDrawerHeaderClassName('sm:px-5')}>
              <SheetTitle className='pr-10'>{t('Details')}</SheetTitle>
              <SheetDescription className='pr-10 wrap-break-word'>
                {model}
              </SheetDescription>
            </SheetHeader>
            <div className={sideDrawerFormClassName('gap-4 sm:px-5')}>
              <section className='grid grid-cols-2 gap-3 rounded-lg border p-3'>
                <div className='col-span-2 space-y-1'>
                  <div className='text-muted-foreground text-xs font-medium'>
                    {t('Model')}
                  </div>
                  <p className='text-sm font-medium break-all'>{model}</p>
                </div>
                <div className='space-y-1'>
                  <div className='text-muted-foreground text-xs font-medium'>
                    {t('Status')}
                  </div>
                  <StatusBadge
                    label={statusLabel}
                    variant={result.status === 'success' ? 'success' : 'danger'}
                    copyable={false}
                  />
                </div>
                <div className='space-y-1'>
                  <div className='text-muted-foreground text-xs font-medium'>
                    {t('Response Time')}
                  </div>
                  <p className='text-sm'>{responseTime}</p>
                </div>
                <div className='space-y-1'>
                  <div className='text-muted-foreground text-xs font-medium'>
                    {t('Endpoint Type')}
                  </div>
                  <p className='text-sm leading-snug wrap-break-word'>
                    {endpointLabel}
                  </p>
                </div>
                {showEffectiveEndpoint && effectiveEndpointLabel && (
                  <div className='space-y-1'>
                    <div className='text-muted-foreground text-xs font-medium'>
                      {t('Test protocol')}
                    </div>
                    <p className='text-sm leading-snug wrap-break-word'>
                      {effectiveEndpointLabel}
                    </p>
                  </div>
                )}
                {upstreamProtocolLabel && (
                  <div className='space-y-1'>
                    <div className='text-muted-foreground text-xs font-medium'>
                      {t('Upstream protocol')}
                    </div>
                    <p className='text-sm leading-snug wrap-break-word'>
                      {upstreamProtocolLabel}
                    </p>
                  </div>
                )}
                {upstreamModel && (
                  <div className='col-span-2 space-y-1'>
                    <div className='text-muted-foreground text-xs font-medium'>
                      {t('Upstream Model')}
                    </div>
                    <p className='text-sm break-all'>{upstreamModel}</p>
                  </div>
                )}
                {systemPrompt && (
                  <div className='col-span-2 space-y-1'>
                    <div className='text-muted-foreground text-xs font-medium'>
                      {t('System Prompt')}
                    </div>
                    <p className='text-sm'>{promptStatus}</p>
                    <p className='text-muted-foreground text-xs wrap-break-word'>
                      {promptDescription}
                    </p>
                  </div>
                )}
                <div className='space-y-1'>
                  <div className='text-muted-foreground text-xs font-medium'>
                    {t('Stream Mode')}
                  </div>
                  <p className='text-sm'>
                    {result.isStream ? t('Streaming') : t('Non-streaming')}
                  </p>
                </div>
              </section>

              {result.status === 'error' && (
                <section className='space-y-2'>
                  <div className='text-muted-foreground text-xs font-medium'>
                    {t('Failure Information')}
                  </div>
                  <p className='text-destructive text-sm leading-relaxed wrap-break-word'>
                    {failureDisplay.summary}
                  </p>
                  {failureDisplay.details && (
                    <pre className='bg-destructive/5 text-destructive m-0 max-w-full rounded-md border p-3 text-xs leading-relaxed wrap-break-word whitespace-pre-wrap'>
                      {failureDisplay.details}
                    </pre>
                  )}
                  {result.httpStatus && (
                    <p className='text-muted-foreground text-xs'>
                      {upstreamTestStatus(result)}
                    </p>
                  )}
                  {result.requestId && (
                    <p className='text-muted-foreground text-xs break-all'>
                      {t('Request ID')}: {result.requestId}
                    </p>
                  )}
                  {result.errorCode && (
                    <p className='text-muted-foreground text-xs break-all'>
                      {t('Error Code')}: {result.errorCode}
                    </p>
                  )}
                </section>
              )}

              {result.status === 'success' &&
                (isStructuredResponse ? (
                  <section className='space-y-2'>
                    <div className='text-muted-foreground text-xs font-medium'>
                      {t('Structured Response')}
                    </div>
                    {result.details?.raw_response_truncated && (
                      <p className='text-xs text-amber-600 dark:text-amber-400'>
                        {t('The full response was truncated to 64 KiB.')}
                      </p>
                    )}
                    {rawResponse ? (
                      <pre className='bg-muted/30 text-foreground m-0 max-h-96 max-w-full overflow-auto rounded-md border p-3 font-mono text-xs leading-relaxed whitespace-pre'>
                        {formattedRawResponse}
                      </pre>
                    ) : (
                      <p className='text-muted-foreground rounded-md border border-dashed p-3 text-sm'>
                        {t('The endpoint returned no structured response.')}
                      </p>
                    )}
                  </section>
                ) : (
                  <>
                    <section className='space-y-2'>
                      <div className='text-muted-foreground text-xs font-medium'>
                        {t('Reasoning Content')}
                      </div>
                      {reasoningContent ? (
                        <pre className='bg-muted/30 text-muted-foreground m-0 max-h-64 max-w-full overflow-auto rounded-md border p-3 text-xs leading-relaxed wrap-break-word whitespace-pre-wrap'>
                          {reasoningContent}
                        </pre>
                      ) : (
                        <p className='text-muted-foreground rounded-md border border-dashed p-3 text-sm'>
                          {t(
                            'The model did not return separate reasoning content.'
                          )}
                        </p>
                      )}
                    </section>

                    <section className='space-y-2'>
                      <div className='text-muted-foreground text-xs font-medium'>
                        {t('Response Content')}
                      </div>
                      {content ? (
                        <pre className='bg-muted/30 text-foreground m-0 max-h-64 max-w-full overflow-auto rounded-md border p-3 text-sm leading-relaxed wrap-break-word whitespace-pre-wrap'>
                          {content}
                        </pre>
                      ) : (
                        <p className='text-muted-foreground rounded-md border border-dashed p-3 text-sm'>
                          {t(
                            'The model did not return displayable response content.'
                          )}
                        </p>
                      )}
                    </section>
                  </>
                ))}

              {!isStructuredResponse && rawResponse && (
                <Collapsible className='rounded-lg border'>
                  <CollapsibleTrigger className='flex w-full cursor-pointer items-center justify-between gap-3 px-3 py-2.5 text-left text-sm font-medium'>
                    <span>{t('Full Response')}</span>
                    <ChevronDown className='text-muted-foreground size-4 shrink-0' />
                  </CollapsibleTrigger>
                  <CollapsibleContent className='border-t p-3'>
                    {result.details?.raw_response_truncated && (
                      <p className='mb-2 text-xs text-amber-600 dark:text-amber-400'>
                        {t('The full response was truncated to 64 KiB.')}
                      </p>
                    )}
                    <pre className='bg-muted/30 text-muted-foreground m-0 max-h-96 max-w-full overflow-auto rounded-md p-3 font-mono text-xs leading-relaxed whitespace-pre'>
                      {formattedRawResponse}
                    </pre>
                  </CollapsibleContent>
                </Collapsible>
              )}
            </div>
            <SheetFooter className={sideDrawerFooterClassName('sm:px-5')}>
              <Button
                variant='outline'
                className='w-full sm:w-auto'
                onClick={() => copyToClipboard(copyText)}
              >
                {copiedText === copyText ? (
                  <Check className='mr-2 h-4 w-4 text-green-600' />
                ) : (
                  <Copy className='mr-2 h-4 w-4' />
                )}
                {t('Copy Details')}
              </Button>
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}

function TestModelsBulkActions({
  table,
  selectedModels,
  disabled,
  onRemoveSelected,
}: {
  table: TanStackTable<ModelRow>
  selectedModels: string[]
  disabled: boolean
  onRemoveSelected: () => void
}) {
  const { t } = useTranslation()
  const { copyToClipboard } = useCopyToClipboard()

  const handleCopySelected = useCallback(() => {
    if (selectedModels.length === 0) return
    void copyToClipboard(selectedModels.join(','))
  }, [copyToClipboard, selectedModels])

  return (
    <BulkActionsToolbar
      table={table}
      entityName='model'
      selectedCount={selectedModels.length}
    >
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              size='sm'
              onClick={handleCopySelected}
              disabled={selectedModels.length === 0}
            />
          }
        >
          <Copy data-icon='inline-start' />
          {t('Copy selected models')}
        </TooltipTrigger>
        <TooltipContent>
          <p>{t('Copy selected models separated by commas (e.g. a,b)')}</p>
        </TooltipContent>
      </Tooltip>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              variant='destructive'
              size='icon'
              onClick={onRemoveSelected}
              disabled={disabled}
              className='size-8'
              aria-label={t('Remove selected models')}
              title={t('Remove selected models')}
            />
          }
        >
          <Trash2 />
          <span className='sr-only'>{t('Remove selected models')}</span>
        </TooltipTrigger>
        <TooltipContent>
          <p>{t('Remove selected models')}</p>
        </TooltipContent>
      </Tooltip>
    </BulkActionsToolbar>
  )
}
