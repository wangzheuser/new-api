import { Ban, Pencil, Plus, RotateCcw, Trash2 } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  DataTableRowActionMenu,
  StaticDataTable,
} from '@/components/data-table'
import {
  sideDrawerContentClassName,
  sideDrawerFormClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import { GroupBadge } from '@/components/group-badge'
import { StatusBadge } from '@/components/status-badge'
import { TableId } from '@/components/table-id'
import { Button } from '@/components/ui/button'
import {
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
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
  SheetHeader,
  SheetTitle,
  SheetDescription,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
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
import { api } from '@/lib/api'
import { formatQuota } from '@/lib/format'

import {
  getAdminPlans,
  getUserSubscriptions,
  createUserSubscription,
  invalidateUserSubscription,
  deleteUserSubscription,
  resetUserSubscriptionsByPlan,
} from '../../api'
import { getRepeatPurchaseModeOptions } from '../../constants'
import { formatTimestamp } from '../../lib'
import type {
  PlanRecord,
  SubscriptionActivationMode,
  SubscriptionApplyMode,
  UserSubscriptionRecord,
} from '../../types'
import { EditUserSubscriptionDialog } from './edit-user-subscription-dialog'

interface Props {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: { id: number; username?: string } | null
  onSuccess?: () => void
}

/** Normalizes the group snapshot used to recommend a renewal target. */
function getBenefitGroups(grantGroups?: string[]) {
  return [...(grantGroups || [])]
    .map((group) => group.trim())
    .filter(Boolean)
    .filter((group, index, groups) => groups.indexOf(group) === index)
    .sort()
}

/** Compares the base and additional groups that define one renewal scope. */
function hasSameBenefits(
  plan: PlanRecord['plan'],
  subscription: UserSubscriptionRecord['subscription']
) {
  if (
    (plan.upgrade_group || '').trim() !==
    (subscription.upgrade_group || '').trim()
  ) {
    return false
  }
  return (
    plan.quota_scope === subscription.quota_scope &&
    JSON.stringify(getBenefitGroups(plan.grant_groups)) ===
      JSON.stringify(getBenefitGroups(subscription.grant_groups))
  )
}

/** Returns the latest non-ended subscription with the same benefit snapshot. */
function findRenewalTarget(
  plan: PlanRecord['plan'] | undefined,
  subscriptions: UserSubscriptionRecord[]
) {
  if (!plan) return undefined
  const now = Date.now() / 1000
  return subscriptions
    .filter((record) => {
      const subscription = record.subscription
      return (
        (subscription.status === 'active' ||
          subscription.status === 'scheduled') &&
        subscription.end_time > now &&
        hasSameBenefits(plan, subscription)
      )
    })
    .sort(
      (left, right) =>
        right.subscription.end_time - left.subscription.end_time ||
        right.subscription.id - left.subscription.id
    )[0]
}

/** Advances the preview by whole plan periods to mirror the backend calculation. */
function calculateSubscriptionEndTime(
  startTime: number,
  plan: PlanRecord['plan'],
  quantity: number
) {
  const end = new Date(startTime * 1000)
  for (let index = 0; index < quantity; index += 1) {
    const value = Number(plan.duration_value || 1)
    switch (plan.duration_unit) {
      case 'year':
        end.setFullYear(end.getFullYear() + value)
        break
      case 'month':
        end.setMonth(end.getMonth() + value)
        break
      case 'day':
        end.setTime(end.getTime() + value * 86400 * 1000)
        break
      case 'hour':
        end.setTime(end.getTime() + value * 3600 * 1000)
        break
      case 'custom':
        end.setTime(end.getTime() + Number(plan.custom_seconds || 0) * 1000)
        break
    }
  }
  return Math.floor(end.getTime() / 1000)
}

function SubscriptionStatusBadge(props: {
  sub: UserSubscriptionRecord['subscription']
  t: (key: string) => string
}) {
  if (props.sub.status === 'scheduled') {
    return (
      <StatusBadge
        label={props.t('Scheduled')}
        variant='info'
        copyable={false}
      />
    )
  }
  // eslint-disable-next-line react-hooks/purity
  const now = Date.now() / 1000
  const isExpired = (props.sub.end_time || 0) > 0 && props.sub.end_time < now
  const isActive = props.sub.status === 'active' && !isExpired
  if (isActive) {
    return (
      <StatusBadge
        label={props.t('Active')}
        variant='success'
        copyable={false}
      />
    )
  }
  if (props.sub.status === 'archived') {
    return (
      <StatusBadge
        label={props.t('Archived')}
        variant='neutral'
        copyable={false}
      />
    )
  }
  if (props.sub.status === 'cancelled') {
    return (
      <StatusBadge
        label={props.t('Invalidated')}
        variant='neutral'
        copyable={false}
      />
    )
  }
  return (
    <StatusBadge
      label={props.t('Expired')}
      variant='neutral'
      copyable={false}
    />
  )
}

export function UserSubscriptionsDialog(props: Props) {
  const { t } = useTranslation()
  const [loading, setLoading] = useState(false)
  const [creating, setCreating] = useState(false)
  const [plans, setPlans] = useState<PlanRecord[]>([])
  const [subs, setSubs] = useState<UserSubscriptionRecord[]>([])
  const [selectedPlanId, setSelectedPlanId] = useState<string>('')
  const [applyMode, setApplyMode] =
    useState<SubscriptionApplyMode>('plan_default')
  const [activationMode, setActivationMode] =
    useState<SubscriptionActivationMode>('immediate')
  const [quantity, setQuantity] = useState(1)
  const [preview, setPreview] =
    useState<UserSubscriptionRecord['subscription']>()
  const [previewing, setPreviewing] = useState(false)
  const [revision, setRevision] = useState('')
  const [resetting, setResetting] = useState(false)
  const [advanceResetTime, setAdvanceResetTime] = useState(true)
  const [resetAction, setResetAction] = useState<{
    planId: number
    planTitle: string
  } | null>(null)
  const [confirmAction, setConfirmAction] = useState<{
    type: 'invalidate' | 'delete'
    subId: number
  } | null>(null)
  const [editRecord, setEditRecord] = useState<UserSubscriptionRecord | null>(
    null
  )

  const planTitleMap = useMemo(() => {
    const map = new Map<number, string>()
    plans.forEach((p) => {
      if (p.plan.id) map.set(p.plan.id, p.plan.title || `#${p.plan.id}`)
    })
    return map
  }, [plans])

  const selectedPlan = plans.find(
    (record) => String(record.plan.id) === selectedPlanId
  )?.plan
  const resolvedApplyMode =
    applyMode === 'plan_default'
      ? selectedPlan?.repeat_purchase_mode
      : applyMode
  const renewalTarget = findRenewalTarget(selectedPlan, subs)
  const canChooseActivation = resolvedApplyMode === 'independent'
  let previewStartTime = 0
  if (selectedPlan) {
    // eslint-disable-next-line react-hooks/purity
    previewStartTime = Date.now() / 1000
    if (activationMode === 'renew') {
      previewStartTime = Math.max(
        previewStartTime,
        renewalTarget?.subscription.end_time || 0
      )
    }
  }
  const previewEndTime = selectedPlan
    ? calculateSubscriptionEndTime(previewStartTime, selectedPlan, quantity)
    : 0

  const loadData = useCallback(async () => {
    if (!props.user?.id) return
    setLoading(true)
    try {
      const [plansRes, subsRes] = await Promise.all([
        getAdminPlans(),
        getUserSubscriptions(props.user.id),
      ])
      if (plansRes.success) setPlans(plansRes.data || [])
      if (subsRes.success) setSubs(subsRes.data || [])
    } catch {
      toast.error(t('Loading failed'))
    } finally {
      setLoading(false)
    }
  }, [props.user?.id, t])

  useEffect(() => {
    if (props.open && props.user?.id) {
      setSelectedPlanId('')
      setApplyMode('plan_default')
      setActivationMode('immediate')
      setQuantity(1)
      loadData()
    }
  }, [props.open, props.user?.id, loadData])

  const handlePlanChange = (value: string) => {
    setSelectedPlanId(value)
    const plan = plans.find((record) => String(record.plan.id) === value)?.plan
    const mode =
      applyMode === 'plan_default' ? plan?.repeat_purchase_mode : applyMode
    setActivationMode(
      mode === 'independent' && findRenewalTarget(plan, subs)
        ? 'renew'
        : 'immediate'
    )
  }

  const handleApplyModeChange = (value: SubscriptionApplyMode) => {
    setApplyMode(value)
    const mode =
      value === 'plan_default' ? selectedPlan?.repeat_purchase_mode : value
    setActivationMode(
      mode === 'independent' && findRenewalTarget(selectedPlan, subs)
        ? 'renew'
        : 'immediate'
    )
  }

  const createSubscriptionForUser = async () => {
    if (!props.user?.id || !selectedPlanId) return
    setCreating(true)
    try {
      const res = await createUserSubscription(props.user.id, {
        plan_id: Number(selectedPlanId),
        apply_mode: applyMode,
        activation_mode: activationMode,
        revision,
        quantity,
      })
      if (res.success) {
        toast.success(res.data?.message || t('Added successfully'))
        setSelectedPlanId('')
        setApplyMode('plan_default')
        setActivationMode('immediate')
        setQuantity(1)
        await loadData()
      }
    } catch {
      toast.error(t('Request failed'))
    } finally {
      setCreating(false)
    }
  }

  const handleCreate = async () => {
    if (!props.user?.id || !selectedPlanId) {
      toast.error(t('Please select a subscription plan'))
      return
    }
    setPreviewing(true)
    try {
      const res = await api.post(
        `/api/subscription/admin/users/${props.user.id}/subscriptions/preview`,
        {
          plan_id: Number(selectedPlanId),
          apply_mode: applyMode,
          activation_mode: activationMode,
          quantity,
        }
      )
      if (res.data.success) {
        setPreview(res.data.data.subscription)
        setRevision(res.data.data.revision)
      }
    } catch {
      toast.error(t('Request failed'))
    } finally {
      setPreviewing(false)
    }
  }

  const handleConfirmAction = async () => {
    if (!confirmAction) return
    try {
      if (confirmAction.type === 'invalidate') {
        const res = await invalidateUserSubscription(confirmAction.subId)
        if (res.success) {
          toast.success(res.data?.message || t('Has been invalidated'))
          await loadData()
          props.onSuccess?.()
        }
      } else {
        const res = await deleteUserSubscription(confirmAction.subId)
        if (res.success) {
          toast.success(t('Archived'))
          await loadData()
          props.onSuccess?.()
        }
      }
    } catch {
      toast.error(t('Operation failed'))
    } finally {
      setConfirmAction(null)
    }
  }

  const handleResetConfirm = async () => {
    if (!props.user?.id || !resetAction) return
    setResetting(true)
    try {
      const res = await resetUserSubscriptionsByPlan(props.user.id, {
        plan_id: resetAction.planId,
        advance_reset_time: advanceResetTime,
      })
      if (res.success) {
        toast.success(
          t('Reset {{count}} active subscriptions', {
            count: res.data?.reset_count || 0,
          })
        )
        await loadData()
        props.onSuccess?.()
      }
    } catch {
      toast.error(t('Operation failed'))
    } finally {
      setResetting(false)
      setResetAction(null)
    }
  }

  return (
    <>
      <Sheet open={props.open} onOpenChange={props.onOpenChange}>
        <SheetContent className={sideDrawerContentClassName('sm:max-w-2xl')}>
          <SheetHeader className={sideDrawerHeaderClassName()}>
            <SheetTitle>{t('User Subscription Management')}</SheetTitle>
            <SheetDescription>
              {props.user?.username || '-'} (ID: {props.user?.id || '-'})
            </SheetDescription>
          </SheetHeader>

          <div className={sideDrawerFormClassName()}>
            <div className='flex flex-col gap-2 sm:flex-row sm:flex-wrap'>
              <Select
                items={plans.map((p) => ({
                  value: String(p.plan.id),
                  label: (
                    <>
                      {p.plan.title}($
                      {Number(p.plan.price_amount || 0).toFixed(2)})
                    </>
                  ),
                }))}
                value={selectedPlanId}
                onValueChange={(v) => v !== null && handlePlanChange(v)}
              >
                <SelectTrigger className='flex-1'>
                  <SelectValue placeholder={t('Select subscription plan')} />
                </SelectTrigger>
                <SelectContent alignItemWithTrigger={false}>
                  <SelectGroup>
                    {plans.map((p) => (
                      <SelectItem key={p.plan.id} value={String(p.plan.id)}>
                        {p.plan.title} ($
                        {Number(p.plan.price_amount || 0).toFixed(2)})
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
              <Select
                items={[
                  { value: 'plan_default', label: t('Follow plan default') },
                  ...getRepeatPurchaseModeOptions(t),
                ]}
                value={applyMode}
                onValueChange={(value) =>
                  value !== null &&
                  handleApplyModeChange(value as SubscriptionApplyMode)
                }
              >
                <SelectTrigger className='sm:w-56'>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent alignItemWithTrigger={false}>
                  <SelectGroup>
                    <SelectItem value='plan_default'>
                      {t('Follow plan default')}
                    </SelectItem>
                    {getRepeatPurchaseModeOptions(t).map((option) => (
                      <SelectItem key={option.value} value={option.value}>
                        {option.label}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
              <Input
                type='number'
                min={1}
                max={1000}
                step={1}
                value={quantity}
                aria-label={t('Quantity')}
                className='sm:w-24'
                onChange={(event) => {
                  const value = Number.parseInt(event.target.value, 10)
                  if (Number.isInteger(value)) {
                    setQuantity(Math.min(1000, Math.max(1, value)))
                  }
                }}
              />
              {canChooseActivation && (
                <Select
                  items={[
                    {
                      value: 'renew',
                      label: t('Renew after current subscription'),
                    },
                    {
                      value: 'immediate',
                      label: t('Activate immediately'),
                    },
                  ]}
                  value={activationMode}
                  onValueChange={(value) =>
                    value !== null &&
                    setActivationMode(value as SubscriptionActivationMode)
                  }
                >
                  <SelectTrigger className='sm:w-56'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent alignItemWithTrigger={false}>
                    <SelectGroup>
                      <SelectItem value='renew'>
                        {t('Renew after current subscription')}
                      </SelectItem>
                      <SelectItem value='immediate'>
                        {t('Activate immediately')}
                      </SelectItem>
                    </SelectGroup>
                  </SelectContent>
                </Select>
              )}
              <Button
                onClick={handleCreate}
                disabled={creating || previewing || !selectedPlanId}
              >
                <Plus className='mr-1 h-4 w-4' />
                {t('Add subscription')}
              </Button>
            </div>

            {selectedPlan && canChooseActivation && (
              <div className='bg-muted/40 text-muted-foreground grid gap-1 rounded-lg border px-3 py-2 text-xs sm:grid-cols-2'>
                <div>
                  {t('Start')}: {formatTimestamp(previewStartTime)}
                </div>
                <div>
                  {t('End')}: {formatTimestamp(previewEndTime)}
                </div>
                <div>
                  {t('Quantity')}: {quantity}
                </div>
                <div>
                  {t('Total Quota')}: {formatQuota(selectedPlan.total_amount)}
                </div>
                {activationMode === 'renew' && renewalTarget && (
                  <div className='sm:col-span-2'>
                    {t('Renewal target')}: #{renewalTarget.subscription.id} ·{' '}
                    {planTitleMap.get(renewalTarget.subscription.plan_id) ||
                      `#${renewalTarget.subscription.plan_id}`}
                  </div>
                )}
                <div className='sm:col-span-2'>
                  {t('One subscription record will be created')}
                </div>
              </div>
            )}

            <StaticDataTable
              className='shrink-0'
              data={loading ? [] : subs}
              getRowKey={(record) => record.subscription.id}
              emptyClassName={loading ? 'py-8' : 'text-muted-foreground py-8'}
              emptyContent={
                loading ? t('Loading...') : t('No subscription records')
              }
              columns={[
                {
                  id: 'id',
                  header: t('ID'),
                  cell: (record) => <TableId value={record.subscription.id} />,
                },
                {
                  id: 'plan',
                  header: t('Plan'),
                  cell: (record) => {
                    const sub = record.subscription

                    return (
                      <div>
                        <div className='font-medium'>
                          {planTitleMap.get(sub.plan_id) || `#${sub.plan_id}`}
                        </div>
                        <div className='text-muted-foreground text-sm'>
                          {t('Source')}: {sub.source || '-'}
                        </div>
                        <div className='text-muted-foreground text-sm'>
                          {t('Allocation count')}:{' '}
                          {Math.max(1, Number(sub.allocation_count || 1))}
                        </div>
                        {sub.upgrade_group && (
                          <div className='mt-1 flex flex-wrap items-center gap-1.5 text-xs'>
                            <span className='text-muted-foreground'>
                              {t('Upgrade Group')}
                            </span>
                            <GroupBadge group={sub.upgrade_group} />
                          </div>
                        )}
                        {sub.status === 'active' && sub.group_on_end && (
                          <div className='mt-1 flex flex-wrap items-center gap-1.5 text-xs'>
                            <span className='text-muted-foreground'>{t('Group on subscription expiry')}</span>
                            <GroupBadge group={sub.group_on_end} />
                          </div>
                        )}
                        {sub.grant_groups.length > 0 && (
                          <div className='mt-1 flex flex-wrap items-center gap-1.5 text-xs'>
                            <span className='text-muted-foreground'>
                              {t('Benefit Groups')}
                            </span>
                            {sub.grant_groups.filter(Boolean).map((group) => (
                              <GroupBadge key={group} group={group} />
                            ))}
                          </div>
                        )}
                      </div>
                    )
                  },
                },
                {
                  id: 'status',
                  header: t('Status'),
                  cell: (record) => (
                    <SubscriptionStatusBadge sub={record.subscription} t={t} />
                  ),
                },
                {
                  id: 'validity',
                  header: t('Validity'),
                  cell: (record) => {
                    const sub = record.subscription

                    return (
                      <div className='text-sm'>
                        <div>
                          {t('Start')}: {formatTimestamp(sub.start_time)}
                        </div>
                        <div>
                          {t('End')}: {formatTimestamp(sub.end_time)}
                        </div>
                      </div>
                    )
                  },
                },
                {
                  id: 'quota',
                  header: t('Total Quota'),
                  cell: (record) => {
                    const sub = record.subscription
                    const total = Number(sub.amount_total || 0)
                    const used = Number(sub.amount_used || 0)
                    return total > 0
                      ? `${formatQuota(used)}/${formatQuota(total)}`
                      : t('Unlimited')
                  },
                },
                {
                  id: 'actions',
                  header: t('Actions'),
                  className: 'text-right',
                  cellClassName: 'text-right',
                  cell: (record) => {
                    const sub = record.subscription
                    const now = Date.now() / 1000
                    const isExpired =
                      (sub.end_time || 0) > 0 && sub.end_time < now
                    const isActive = sub.status === 'active' && !isExpired
                    const isScheduled = sub.status === 'scheduled'

                    return (
                      <DataTableRowActionMenu ariaLabel={t('Actions')}>
                        <DropdownMenuItem onClick={() => setEditRecord(record)}>
                          {t('Edit')}
                          <DropdownMenuShortcut>
                            <Pencil size={16} />
                          </DropdownMenuShortcut>
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          disabled={!isActive}
                          onClick={() => {
                            setAdvanceResetTime(true)
                            setResetAction({
                              planId: sub.plan_id,
                              planTitle:
                                planTitleMap.get(sub.plan_id) ||
                                `#${sub.plan_id}`,
                            })
                          }}
                        >
                          {t('Reset quota')}
                          <DropdownMenuShortcut>
                            <RotateCcw size={16} />
                          </DropdownMenuShortcut>
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          disabled={!isActive && !isScheduled}
                          onClick={() =>
                            setConfirmAction({
                              type: 'invalidate',
                              subId: sub.id,
                            })
                          }
                        >
                          {t('Invalidate')}
                          <DropdownMenuShortcut>
                            <Ban size={16} />
                          </DropdownMenuShortcut>
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant='destructive'
                          onClick={() =>
                            setConfirmAction({
                              type: 'delete',
                              subId: sub.id,
                            })
                          }
                        >
                          {t('Archive')}
                          <DropdownMenuShortcut>
                            <Trash2 size={16} />
                          </DropdownMenuShortcut>
                        </DropdownMenuItem>
                      </DataTableRowActionMenu>
                    )
                  },
                },
              ]}
            />
          </div>
        </SheetContent>
      </Sheet>

      {confirmAction && (
        <ConfirmDialog
          open
          onOpenChange={(v) => !v && setConfirmAction(null)}
          title={
            confirmAction.type === 'invalidate'
              ? t('Confirm invalidate')
              : t('Archive subscription?')
          }
          desc={
            confirmAction.type === 'invalidate'
              ? t(
                  'After invalidating, this subscription will be immediately deactivated. Historical records are not affected. Continue?'
                )
              : t(
                  'Deleting will permanently remove this subscription record (including benefit details). Continue?'
                )
          }
          handleConfirm={handleConfirmAction}
          destructive={confirmAction.type === 'delete'}
        />
      )}

      {editRecord && (
        <EditUserSubscriptionDialog
          open
          onOpenChange={(open) => !open && setEditRecord(null)}
          record={editRecord}
          planTitle={
            planTitleMap.get(editRecord.subscription.plan_id) ||
            `#${editRecord.subscription.plan_id}`
          }
          onSuccess={async () => {
            await loadData()
            props.onSuccess?.()
          }}
        />
      )}

      {preview && (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setPreview(undefined)}
          title={
            resolvedApplyMode === 'replace'
              ? t('Replace current subscription?')
              : t('Add subscription')
          }
          desc={
            preview.id
              ? `${t('Subscription')} #${preview.id}`
              : t('One subscription record will be created')
          }
          confirmText={t('Confirm')}
          handleConfirm={async () => {
            await createSubscriptionForUser()
            setPreview(undefined)
          }}
          isLoading={creating}
          destructive={resolvedApplyMode === 'replace'}
        >
          <dl className='grid grid-cols-2 gap-2 text-sm'>
            <dt>{t('Start')}</dt>
            <dd>{formatTimestamp(preview.start_time)}</dd>
            <dt>{t('End')}</dt>
            <dd>{formatTimestamp(preview.end_time)}</dd>
            <dt>{t('Total Quota')}</dt>
            <dd>
              {preview.amount_total === 0
                ? t('Unlimited')
                : formatQuota(preview.amount_total)}
            </dd>
            <dt>{t('Used')}</dt>
            <dd>{formatQuota(preview.amount_used)}</dd>
            <dt>{t('Allocation count')}</dt>
            <dd>{preview.allocation_count}</dd>
            <dt>{t('Benefit Group')}</dt>
            <dd>{preview.grant_groups.join(', ') || '—'}</dd>
            <dt>{t('Upgrade Group')}</dt>
            <dd>{preview.upgrade_group || '—'}</dd>
            <dt>{t('Wallet fallback')}</dt>
            <dd>
              {preview.allow_wallet_overflow ? t('Enabled') : t('Disabled')}
            </dd>
          </dl>
        </ConfirmDialog>
      )}

      {resetAction && (
        <ConfirmDialog
          open
          onOpenChange={(v) => !v && setResetAction(null)}
          title={t('Reset subscription quota')}
          desc={t('Reset active {{plan}} subscriptions for this user?', {
            plan: resetAction.planTitle,
          })}
          confirmText={t('Reset quota')}
          handleConfirm={handleResetConfirm}
          isLoading={resetting}
        >
          <label className='flex items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm'>
            <span>{t('Advance next reset time')}</span>
            <Switch
              checked={advanceResetTime}
              onCheckedChange={(checked) => setAdvanceResetTime(!!checked)}
              aria-label={t('Advance next reset time')}
            />
          </label>
        </ConfirmDialog>
      )}
    </>
  )
}
