import type { TFunction } from 'i18next'

import type { LogOtherData } from '../types'

type Status = LogOtherData['stream_status']

export function formatLateUsage(
  t: TFunction,
  delivery: NonNullable<NonNullable<Status>['delivery']>
): string {
  const label = t('Final usage arrived after disconnect')
  const end = delivery.terminal_received_at_unix_ms
  const cancel = delivery.client_canceled_at_unix_ms
  if (!end || !cancel || end <= cancel) return label
  return `${label} · ${((end - cancel) / 1000).toFixed(2)} s`
}

export function getStreamIssue(
  t: TFunction,
  status: Status,
  pending?: boolean
) {
  const delivery = status?.delivery
  const event = delivery?.terminal_event
  const reason = status?.end_reason
  const write = delivery?.terminal_write
  const failed =
    event === 'response.failed' ||
    event === 'response.error' ||
    event === 'error' ||
    delivery?.response_status === 'failed'
  const received = delivery?.usage_source === 'upstream'
  const missing = pending || delivery?.usage_source === 'missing'
  const disconnected = reason === 'client_gone' || write === 'skipped'
  const canceled =
    event === 'response.cancelled' || event === 'response.canceled'

  let label: string
  let warning = false
  if (failed) label = t('Upstream failed')
  else if (write === 'failed') label = t('Downstream write failed')
  else if (disconnected) {
    label = t('Downstream disconnected')
    warning = !missing
  } else if (
    event === 'response.incomplete' &&
    delivery?.incomplete_reason === 'agent_task_unavailable'
  ) {
    label = t('Subagent task not executed')
  } else if (canceled) {
    label = t('Response canceled')
    warning = true
  } else if (status?.status === 'error' || (status?.error_count ?? 0) > 0) {
    if (reason === 'eof' && !event) label = t('Missing final event')
    else if (reason === 'timeout') label = t('Stream timeout')
    else if (reason === 'scanner_error') label = t('Upstream read failed')
    else if (reason === 'ping_fail') label = t('Downstream write failed')
    else label = t('Stream interrupted')
  } else if (pending) {
    label = t('Pending review')
    warning = true
  } else return null

  let receipt: string | undefined
  if (pending) {
    if (label !== t('Pending review')) receipt = t('Pending review')
  } else if (received && delivery?.usage_after_cancel) {
    receipt = formatLateUsage(t, delivery)
  } else if (received) receipt = t('Usage received')
  else if (missing) receipt = t('Missing usage receipt')
  return { label, warning, receipt }
}
