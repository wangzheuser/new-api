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
import { z } from 'zod'

import type { ModelInputModalities } from '@/lib/model-input-modalities'

// ============================================================================
// Channel Schema & Types
// ============================================================================

export const channelInfoSchema = z.object({
  is_multi_key: z.boolean().default(false),
  multi_key_size: z.number().default(0),
  multi_key_status_list: z.record(z.string(), z.number()).optional(),
  multi_key_disabled_reason: z.record(z.string(), z.string()).optional(),
  multi_key_disabled_time: z.record(z.string(), z.number()).optional(),
  multi_key_polling_index: z.number().default(0),
  multi_key_mode: z.enum(['random', 'polling']).default('random'),
  key_concurrency_limit: z.number().int().min(0).max(1_000_000).default(0),
})

export type ChannelInfo = z.infer<typeof channelInfoSchema>

export const channelSchema = z.object({
  id: z.number(),
  type: z.number(),
  key: z.string(),
  openai_organization: z.string().nullish(),
  test_model: z.string().nullish(),
  status: z.number(), // 1: enabled, 0: manual disabled, 2: auto disabled
  name: z.string(),
  weight: z.number().nullish(),
  created_time: z.number(),
  test_time: z.number(),
  response_time: z.number(), // in milliseconds
  base_url: z.string().nullish(),
  other: z.string().default(''),
  balance: z.number().default(0), // in USD
  balance_updated_time: z.number(),
  models: z.string().default(''),
  group: z.string().default('default'),
  used_quota: z.number().default(0),
  model_mapping: z.string().nullish(),
  status_code_mapping: z.string().nullish(),
  priority: z.number().nullish(),
  auto_ban: z.number().nullish(),
  other_info: z.string().default(''),
  tag: z.string().nullish(),
  setting: z.string().nullish(),
  param_override: z.string().nullish(),
  header_override: z.string().nullish(),
  remark: z.string().default(''),
  max_input_tokens: z.number().default(0),
  channel_info: channelInfoSchema.default({
    is_multi_key: false,
    multi_key_size: 0,
    multi_key_polling_index: 0,
    multi_key_mode: 'random',
    key_concurrency_limit: 0,
  }),
  settings: z.string().default('{}'), // other_settings JSON
  temporary_auto_disable: z
    .object({
      disabled_until: z.number(),
      config_fingerprint: z.string().optional(),
      key_fingerprint: z.string().optional(),
      sample_size: z.number(),
      minimum_sample_size: z.number(),
      requests: z.number(),
      errors: z.number(),
      error_rate_percent: z.number(),
      status_codes: z.string(),
      scope: z.string().optional(),
      model: z.string().optional(),
      status_code: z.number().optional(),
      reason: z.string().optional(),
      mechanism: z.string().optional(),
    })
    .optional(),
})

export type Channel = z.infer<typeof channelSchema>

export type ChannelWritePayload = Omit<Partial<Channel>, 'channel_info'> & {
  channel_info?: Partial<ChannelInfo>
}

// ============================================================================
// Channel Settings Types
// ============================================================================

export interface ChannelSettings {
  force_format?: boolean
  thinking_to_content?: boolean
  proxy?: string
  pass_through_body_enabled?: boolean
  system_prompt?: string
  system_prompt_override?: boolean
  model_system_prompts?: Record<string, string>
  model_input_modalities?: ModelInputModalities
  model_context_fallbacks?: Record<string, ModelContextFallback>
  protocol_policy?: ChannelProtocolPolicy
}

export type TextEndpointType =
  | 'openai'
  | 'openai-response'
  | 'anthropic'
  | 'gemini'

export interface ProtocolCapability {
  non_stream: boolean
  stream: boolean
  mode?: 'native' | 'normalized'
  reasoning_history?: 'preserve' | 'strip'
}

export type ProtocolCapabilities = Partial<
  Record<TextEndpointType, ProtocolCapability>
>
export type ProtocolOverrides = Partial<
  Record<TextEndpointType, Partial<ProtocolCapability>>
>
export interface ModelProtocolProfile {
  native?: ProtocolCapabilities
  overrides?: ProtocolOverrides
}

export interface ChannelProtocolPolicy {
  native: Partial<Record<TextEndpointType, ProtocolCapability>>
  model_overrides?: Record<string, ModelProtocolProfile>
  runtime_fallback?: boolean
  auto_convert: boolean
  max_quality: 'good' | 'fair'
}

export interface ModelContextFallback {
  source_context_window_tokens: number
  threshold_percent?: number
  fallback_model: string
  fallback_context_window_tokens: number
  route_mode: 'same_channel' | 'cross_channel'
  target_channel_ids?: number[]
}

export interface ChannelOtherSettings {
  azure_responses_version?: string
  vertex_key_type?: 'json' | 'api_key'
  openrouter_enterprise?: boolean
  aws_key_type?: 'ak_sk' | 'api_key'
  allow_service_tier?: boolean
  conversation_log_enabled?: boolean
  disable_store?: boolean
  allow_safety_identifier?: boolean
  allow_include_obfuscation?: boolean
  allow_inference_geo?: boolean
  allow_speed?: boolean
  claude_beta_query?: boolean
  disable_task_polling_sleep?: boolean
  upstream_model_update_check_enabled?: boolean
  upstream_model_update_auto_sync_enabled?: boolean
  upstream_model_update_ignored_models?: string[]
  upstream_model_update_last_check_time?: number
  upstream_model_update_last_detected_models?: string[]
  advanced_custom?: AdvancedCustomConfig
}

export interface AdvancedCustomConfig {
  advanced_routes?: AdvancedCustomRoute[]
}

export interface AdvancedCustomRoute {
  incoming_path?: string
  upstream_path?: string
  converter?: AdvancedCustomConverter
  models?: string[]
  auth?: AdvancedCustomRouteAuth
}

export interface AdvancedCustomRouteAuth {
  type?: AdvancedCustomAuthType
  name?: string
  value?: string
}

export type AdvancedCustomConverter =
  | 'none'
  | 'anthropic_messages_to_openai_chat_completions'
  | 'openai_chat_completions_to_anthropic_messages'
  | 'openai_chat_completions_to_openai_responses'
  | 'openai_responses_to_openai_chat_completions'
  | 'openai_responses_to_gemini_generate_content'
  | 'gemini_generate_content_to_openai_chat_completions'
  | 'openai_chat_completions_to_gemini_generate_content'

export type AdvancedCustomAuthType = 'none' | 'header' | 'query'

// ============================================================================
// API Response Types
// ============================================================================

export interface GetChannelsResponse {
  success: boolean
  message?: string
  data?: {
    items: Channel[]
    total: number
    page: number
    page_size: number
    type_counts?: Record<string, number>
  }
}

export interface SearchChannelsResponse {
  success: boolean
  message?: string
  data?: {
    items: Channel[]
    total: number
    type_counts?: Record<string, number>
  }
}

export interface GetChannelResponse {
  success: boolean
  message?: string
  data?: Channel
}

export interface ChannelOpsResponse {
  success: boolean
  message?: string
  data?: {
    retry_times: number
    redis_enabled: boolean
    auto_disable_defaults: {
      status_codes: string
      sample_size: number
      minimum_sample_size: number
      error_rate_percent: number
      disable_minutes: number
    }
  }
}

export interface ChannelTestResponse {
  http_status?: number
  upstream_status?: number
  request_id?: string
  success: boolean
  message?: string
  message_key?: string
  error_code?: string
  time?: number
  data?: ChannelTestResponseDetails
}

export interface ChannelTestResponseDetails {
  response_time?: number
  error?: string
  effective_endpoint_type?: string
  upstream_endpoint_type?: string
  upstream_model?: string
  system_prompt?: {
    applied: boolean
    source?: string
    matched_model?: string
    bypass_reason?: string
  }
  stream?: boolean
  content?: string
  reasoning_content?: string
  raw_response?: string
  raw_response_truncated?: boolean
}

export interface ChannelTestOutcome {
  httpStatus?: number
  upstreamStatus?: number
  requestId?: string
  success: boolean
  responseTime?: number
  error?: string
  errorCode?: string
  details?: ChannelTestResponseDetails
}

export interface ChannelTestImage {
  mime_type: string
  data: string
}

export interface ChannelConnectionTestRequest {
  images?: ChannelTestImage[]
  model: string
  user_prompt: string
  endpoint_type?: string
  stream?: boolean
  key_index?: number
  key_pool_version?: string
}

export interface ChannelProtocolProbeResponse extends ChannelTestResponse {
  model: string
  endpoint_type: TextEndpointType
  stream: boolean
  http_status: number
  classification:
    | 'confirmed'
    | 'path_mismatch'
    | 'auth_error'
    | 'rate_limited'
    | 'upstream_error'
    | 'transport_error'
  probe_case:
    | 'basic'
    | 'assistant_history'
    | 'tool_cycle'
    | 'reasoning_history'
    | 'invalid_tool_id'
    | 'tool_id_collision'
  capability_level: 'endpoint' | 'semantic'
  effective_route_mode: 'native' | 'normalized' | 'converted'
  recommended_mode: 'native' | 'normalized' | 'unsupported'
}

export interface ChannelNativeProbeDraft {
  channel_id?: number
  channel: ChannelWritePayload
}

export interface ChannelNativeProbeRequest extends ChannelNativeProbeDraft {
  model: string
  endpoint_type: TextEndpointType
  stream: boolean
  probe_case: ChannelProtocolProbeResponse['probe_case']
}

export interface ChannelPromptTestRequest {
  model: string
  system_prompt: string
  user_prompt: string
}

export interface ChannelPromptTestResponse {
  success: boolean
  message?: string
  error_code?: string
  time?: number
  data?: {
    content?: string
  }
}

export interface ChannelBalanceResponse {
  success: boolean
  message?: string
  message_key?: string
  balance?: number
  currency?: string
}

export interface FetchModelsResponse {
  success: boolean
  message?: string
  data?: string[]
}

export interface CopyChannelResponse {
  success: boolean
  message?: string
  data?: {
    id: number
  }
}

// ============================================================================
// Multi-Key Management Types
// ============================================================================

export interface MultiKeyCooldown {
  scope: 'key' | 'channel'
  model?: string
  category?: string
  reason?: string
  disabled_until: number
  state: 'cooling' | 'pending_probe'
}
export interface KeyStatus {
  cooldowns?: MultiKeyCooldown[]
  index: number
  status: number // 1: enabled, 2: manual disabled, 3: auto disabled
  effective_status:
    | 'enabled'
    | 'temporary_disabled'
    | 'auto_disabled'
    | 'manual_disabled'
  temporary_disabled: boolean
  disabled_time?: number
  disabled_until?: number
  last_status_code?: number
  reason?: string
  key_preview?: string
}

export type MultiKeyTestClassification =
  | 'available'
  | 'auth_failed'
  | 'quota_exhausted'
  | 'rate_limited'
  | 'model_forbidden'
  | 'configuration_error'
  | 'upstream_error'
  | 'network_error'
  | 'response_error'

export interface MultiKeyTestResult {
  key_index: number
  key_pool_version?: string
  success: boolean
  classification: MultiKeyTestClassification
  http_status?: number
  time?: number
  error_code?: string
  message?: string
  tested_at: number
}

export type MultiKeyConfirmAction = {
  type:
    | 'enable'
    | 'disable'
    | 'delete'
    | 'enable-all'
    | 'disable-all'
    | 'delete-disabled'
    | 'disable-unavailable'
    | 'enable-available'
  keyIndex?: number
  keyIndexes?: number[]
  keyPoolVersion?: string
}

export interface MultiKeyManageResponse<T> {
  success: boolean
  message?: string
  message_key?: string
  message_params?: Record<string, unknown>
  error_code?: string
  data?: T
}

export type MultiKeyStatusResponse = MultiKeyManageResponse<{
  key_count: number
  key_pool_version: string
  keys: KeyStatus[]
  total: number
  page: number
  page_size: number
  total_pages: number
  enabled_count: number
  manual_disabled_count: number
  auto_disabled_count: number
  temporary_disabled_count: number
}>

// ============================================================================
// API Request Parameters
// ============================================================================

export type ChannelSortBy =
  | 'id'
  | 'name'
  | 'priority'
  | 'balance'
  | 'response_time'
  | 'test_time'

export type ChannelSortOrder = 'asc' | 'desc'

export interface GetChannelsParams {
  p?: number
  page_size?: number
  status?: string // 'enabled', 'disabled', or empty for all
  type?: number
  group?: string
  id_sort?: boolean
  tag_mode?: boolean
  sort_by?: ChannelSortBy
  sort_order?: ChannelSortOrder
}

export interface SearchChannelsParams {
  keyword?: string
  group?: string
  model?: string
  status?: string
  type?: number
  id_sort?: boolean
  tag_mode?: boolean
  sort_by?: ChannelSortBy
  sort_order?: ChannelSortOrder
  p?: number
  page_size?: number
}

export interface ChannelTestParams {
  test_model?: string
}

export interface CopyChannelParams {
  suffix?: string
  reset_balance?: boolean
}

export interface MultiKeyManageParams {
  channel_id: number
  action:
    | 'get_key_status'
    | 'clear_key_cooldown'
    | 'disable_key'
    | 'enable_key'
    | 'enable_keys'
    | 'disable_keys'
    | 'enable_all_keys'
    | 'disable_all_keys'
    | 'delete_key'
    | 'delete_disabled_keys'
  key_index?: number
  key_indexes?: number[]
  key_pool_version?: string
  page?: number
  page_size?: number
  status?: number // 1=enabled, 2=manual_disabled, 3=auto_disabled
}

export interface BatchDeleteParams {
  ids: number[]
}

export interface BatchSetTagParams {
  ids: number[]
  tag: string | null
}

export interface TagOperationParams {
  tag: string
  new_tag?: string
  priority?: number
  weight?: number
  model_mapping?: string
  models?: string
  groups?: string
}

// ============================================================================
// Form Data Types
// ============================================================================

export interface ChannelFormData {
  name: string
  type: number
  base_url: string
  key: string
  openai_organization?: string
  models: string
  group: string
  model_mapping?: string
  priority?: number
  weight?: number
  test_model?: string
  auto_ban?: number
  auto_disable_use_global?: boolean
  auto_disable_sample_size?: number
  auto_disable_minimum_sample_size?: number
  auto_disable_error_rate_percent?: number
  auto_disable_disable_minutes?: number
  status: number
  status_code_mapping?: string
  tag?: string
  remark?: string
  setting?: string
  param_override?: string
  header_override?: string
  settings?: string
  other?: string
  // Multi-key specific
  multi_key_mode?: 'single' | 'batch' | 'multi_to_single'
  multi_key_type?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
}

// ============================================================================
// Add Channel Request (special structure)
// ============================================================================

export interface AddChannelRequest {
  mode: 'single' | 'batch' | 'multi_to_single'
  multi_key_mode?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
  channel: ChannelWritePayload
}

export type UpdateChannelRequest = ChannelWritePayload & {
  key_mode?: 'append' | 'replace'
  multi_key_mode?: 'random' | 'polling'
}
