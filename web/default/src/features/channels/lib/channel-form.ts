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

import { validateInputPolicies } from '@/features/input-policies/policy'
import { parseHttpStatusCodeRules } from '@/lib/http-status-code-rules'
import {
  filterModelInputModalitiesForModels,
  modelInputModalitiesSchema,
  parseModelInputModalities,
  type ModelInputModalities,
} from '@/lib/model-input-modalities'

import {
  CHANNEL_STATUS,
  ERROR_MESSAGES,
  MODEL_FETCHABLE_TYPES,
} from '../constants'
import type {
  Channel,
  ChannelNativeProbeDraft,
  ChannelWritePayload,
  UpdateChannelRequest,
} from '../types'
import {
  CHANNEL_TYPE_ADVANCED_CUSTOM,
  advancedCustomConfigUsesRelativeUpstreamPath,
  parseAdvancedCustomConfig,
  stringifyAdvancedCustomConfig,
  validateAdvancedCustomConfig,
} from './advanced-custom'
import { parseAgentHeaderDefaults } from './agent-header-presets'
import { parseContextFallbackValue } from './model-context-fallback'

// ============================================================================
// Form Validation Schema
// ============================================================================

const MAX_MODEL_SYSTEM_PROMPT_ENTRIES = 256
const MAX_MODEL_SYSTEM_PROMPT_BYTES = 64 * 1024
const MAX_CHANNEL_SETTING_BYTES = 64 * 1024 - 1
const MAX_MODEL_PROTOCOL_OVERRIDES = 256
const TEXT_PROTOCOL_ENDPOINTS = new Set([
  'openai',
  'openai-response',
  'anthropic',
  'gemini',
])

function parseOptionalJson(value: string | undefined): unknown {
  if (!value?.trim()) return undefined
  return JSON.parse(value)
}

function isJsonObjectValue(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isOptionalJsonObject(value: string | undefined): boolean {
  try {
    const parsed = parseOptionalJson(value)
    return parsed === undefined || isJsonObjectValue(parsed)
  } catch {
    return false
  }
}

function isOptionalModelMapping(value: string | undefined): boolean {
  try {
    const parsed = parseOptionalJson(value)
    if (parsed === undefined) return true
    if (!isJsonObjectValue(parsed)) return false
    return Object.values(parsed).every((item) => typeof item === 'string')
  } catch {
    return false
  }
}

function isOptionalStatusCodeMapping(value: string | undefined): boolean {
  try {
    const parsed = parseOptionalJson(value)
    if (parsed === undefined) return true
    if (!isJsonObjectValue(parsed)) return false
    return Object.entries(parsed).every(([from, to]) => {
      const fromCode = Number(from)
      const toCode = Number(to)
      return (
        Number.isInteger(fromCode) &&
        Number.isInteger(toCode) &&
        fromCode >= 100 &&
        fromCode <= 599 &&
        toCode >= 100 &&
        toCode <= 599
      )
    })
  } catch {
    return false
  }
}

function getContextFallbacksError(value: string | undefined): string | null {
  return parseContextFallbackValue(value || '').error?.message ?? null
}

function getNativeCapabilitiesError(value: unknown): string | null {
  if (!isJsonObjectValue(value) || Object.keys(value).length === 0) {
    return 'At least one native protocol is required'
  }
  for (const [endpointType, capability] of Object.entries(value)) {
    if (!TEXT_PROTOCOL_ENDPOINTS.has(endpointType)) {
      return 'Protocol policy contains an unsupported endpoint type'
    }
    if (!isJsonObjectValue(capability)) {
      return 'Protocol capability must be an object'
    }
    const nonStream = capability.non_stream === true
    const stream = capability.stream === true
    if (!nonStream && !stream) {
      return 'Each native protocol must enable normal or streaming requests'
    }
    const mode = capability.mode ?? 'native'
    if (mode !== 'native' && mode !== 'normalized') {
      return 'Protocol handling mode must be native or normalized'
    }
    if (
      mode === 'normalized' &&
      endpointType !== 'anthropic' &&
      endpointType !== 'openai-response'
    ) {
      return 'Compatible normalization is unavailable for this protocol'
    }
    if (capability.reasoning_history !== undefined) {
      if (mode !== 'normalized' || endpointType !== 'anthropic') {
        return 'Reasoning history policy requires normalized Claude Messages'
      }
      if (
        capability.reasoning_history !== 'preserve' &&
        capability.reasoning_history !== 'strip'
      ) {
        return 'Reasoning history policy must be preserve or strip'
      }
    }
  }
  return null
}

function getProtocolPolicyError(value: string | undefined): string | null {
  if (!value?.trim()) return null
  try {
    const policy = JSON.parse(value)
    if (!isJsonObjectValue(policy)) return 'Protocol policy must be an object'
    const nativeError = getNativeCapabilitiesError(policy.native)
    if (nativeError) return nativeError
    if (policy.max_quality !== 'good' && policy.max_quality !== 'fair') {
      return 'Conversion quality must be good or fair'
    }
    if (
      policy.runtime_fallback !== undefined &&
      typeof policy.runtime_fallback !== 'boolean'
    ) {
      return 'Protocol policy must be valid JSON'
    }
    if (typeof policy.auto_convert !== 'boolean') {
      return 'Auto conversion must be explicitly enabled or disabled'
    }
    if (policy.model_overrides !== undefined) {
      if (!isJsonObjectValue(policy.model_overrides)) {
        return 'Model protocol overrides must be an object'
      }
      const entries = Object.entries(policy.model_overrides)
      if (entries.length > MAX_MODEL_PROTOCOL_OVERRIDES) {
        return 'Model protocol overrides cannot exceed 256'
      }
      for (const [model, profile] of entries) {
        if (!model.trim() || model !== model.trim() || model.length > 255) {
          return 'Model protocol override contains an invalid model name'
        }
        if (!isJsonObjectValue(profile)) {
          return 'Model protocol profile must be an object'
        }
        if (profile.overrides !== undefined) {
          if (
            !isJsonObjectValue(profile.overrides) ||
            profile.native !== undefined ||
            !Object.keys(profile.overrides).length
          ) {
            return 'Model protocol profile must be an object'
          }
          for (const [endpoint, patch] of Object.entries(profile.overrides)) {
            if (
              !TEXT_PROTOCOL_ENDPOINTS.has(endpoint) ||
              !isJsonObjectValue(patch) ||
              !Object.keys(patch).length
            ) {
              return 'Protocol capability must be an object'
            }
            if (
              ['non_stream', 'stream'].some(
                (mode) =>
                  patch[mode] !== undefined && typeof patch[mode] !== 'boolean'
              )
            ) {
              return 'Protocol capability must be an object'
            }
            const defaults = isJsonObjectValue(policy.native)
              ? policy.native[endpoint]
              : undefined
            const effective: Record<string, unknown> = {
              ...(isJsonObjectValue(defaults) ? defaults : {}),
              ...patch,
              non_stream: true,
            }
            if (
              patch.mode === 'native' &&
              patch.reasoning_history === undefined
            ) {
              delete effective.reasoning_history
            }
            const error = getNativeCapabilitiesError({ [endpoint]: effective })
            if (error) return error
          }
          continue
        }
        const profileError = getNativeCapabilitiesError(profile.native)
        if (profileError) return profileError
      }
    }
    return null
  } catch {
    return 'Protocol policy must be valid JSON'
  }
}

function isCodexCredential(value: string | undefined): boolean {
  try {
    const parsed = parseOptionalJson(value)
    if (parsed === undefined) return true
    return (
      isJsonObjectValue(parsed) &&
      typeof parsed.access_token === 'string' &&
      parsed.access_token.trim().length > 0 &&
      typeof parsed.account_id === 'string' &&
      parsed.account_id.trim().length > 0
    )
  } catch {
    return false
  }
}

function isVertexJsonKey(value: string | undefined): boolean {
  try {
    const parsed = parseOptionalJson(value)
    if (parsed === undefined) return true
    if (Array.isArray(parsed)) {
      return parsed.every((item) => isJsonObjectValue(item))
    }
    return isJsonObjectValue(parsed)
  } catch {
    return false
  }
}

function addRequiredIssue(
  ctx: z.RefinementCtx,
  path: string,
  message: string
): void {
  ctx.addIssue({
    code: z.ZodIssueCode.custom,
    path: [path],
    message,
  })
}

const KEY_CONCURRENCY_LIMIT_ERROR =
  'Key concurrency limit must be an integer between 0 and 1,000,000'

export const channelFormSchema = z
  .object({
    name: z.string().min(1, ERROR_MESSAGES.REQUIRED_NAME),
    type: z.number().min(0, ERROR_MESSAGES.REQUIRED_TYPE),
    base_url: z.string().optional(),
    key: z.string(),
    key_concurrency_limit: z
      .number({ error: KEY_CONCURRENCY_LIMIT_ERROR })
      .int(KEY_CONCURRENCY_LIMIT_ERROR)
      .min(0, KEY_CONCURRENCY_LIMIT_ERROR)
      .max(1_000_000, KEY_CONCURRENCY_LIMIT_ERROR),
    openai_organization: z.string().optional(),
    models: z.string().min(1, ERROR_MESSAGES.REQUIRED_MODELS),
    group: z.array(z.string()).min(1, ERROR_MESSAGES.REQUIRED_GROUP),
    model_mapping: z
      .string()
      .optional()
      .refine(
        isOptionalModelMapping,
        'Model mapping must be a JSON object with string values'
      ),
    priority: z.number().optional(),
    weight: z.number().optional(),
    test_model: z.string().optional(),
    auto_ban: z.number().optional(),
    auto_disable_use_global: z.boolean(),
    auto_disable_sample_size: z.number().int().min(1).max(1000),
    auto_disable_minimum_sample_size: z.number().int().min(1).max(1000),
    auto_disable_error_rate_percent: z.number().int().min(1).max(100),
    auto_disable_disable_minutes: z.number().int().min(1).max(1440),
    multi_key_auto_disable_use_global: z.boolean(),
    multi_key_temporary_status_codes: z.string(),
    multi_key_persistent_status_codes: z.string(),
    multi_key_temporary_disable_minutes: z.number().int().min(1).max(1440),
    status: z.number(),
    status_code_mapping: z
      .string()
      .optional()
      .refine(
        isOptionalStatusCodeMapping,
        'Status code mapping must use valid HTTP status codes'
      ),
    tag: z.string().optional(),
    remark: z
      .string()
      .max(255, 'Remark must be less than 255 characters')
      .optional(),
    setting: z
      .string()
      .optional()
      .refine(isOptionalJsonObject, ERROR_MESSAGES.INVALID_JSON),
    param_override: z
      .string()
      .optional()
      .refine(isOptionalJsonObject, ERROR_MESSAGES.INVALID_JSON),
    header_override: z
      .string()
      .optional()
      .refine(isOptionalJsonObject, ERROR_MESSAGES.INVALID_JSON),
    settings: z
      .string()
      .optional()
      .refine(isOptionalJsonObject, ERROR_MESSAGES.INVALID_JSON)
      .refine(
        (value) => validateInputPolicies(value || '{}'),
        'Invalid input policy. Check model budgets and percentages.'
      ),
    advanced_custom: z.string().optional(),
    other: z.string().optional(),
    // Multi-key options (not sent to backend directly)
    multi_key_mode: z.enum(['single', 'batch', 'multi_to_single']).optional(),
    multi_key_type: z.enum(['random', 'polling']).optional(),
    batch_add_set_key_prefix_2_name: z.boolean().optional(),
    key_mode: z.enum(['append', 'replace']).optional(), // For editing multi-key channels
    // Channel extra settings (stored in setting JSON, not sent directly)
    agent_header_preset: z.enum(['', 'codex', 'claude']).optional(),
    agent_header_defaults: z
      .string()
      .optional()
      .refine(
        (value) => parseAgentHeaderDefaults(value) !== null,
        ERROR_MESSAGES.INVALID_JSON
      ),
    force_format: z.boolean().optional(),
    thinking_to_content: z.boolean().optional(),
    proxy: z.string().optional(),
    pass_through_body_enabled: z.boolean().optional(),
    system_prompt: z.string().optional(),
    system_prompt_override: z.boolean().optional(),
    model_system_prompts: z.record(z.string(), z.string()).optional(),
    model_input_modalities: modelInputModalitiesSchema.optional(),
    model_context_fallbacks: z.string().optional(),
    protocol_policy: z.string().optional(),
    // Channel history limit (stored in settings JSON)
    history_turn_limit: z
      .number({
        error: 'History turn limit must be an integer between 0 and 10000',
      })
      .int('History turn limit must be an integer between 0 and 10000')
      .min(0, 'History turn limit must be an integer between 0 and 10000')
      .max(10000, 'History turn limit must be an integer between 0 and 10000')
      .optional(),
    // Type-specific settings (stored in settings JSON)
    is_enterprise_account: z.boolean().optional(), // OpenRouter specific
    vertex_key_type: z.enum(['json', 'api_key']).optional(), // Vertex AI specific
    aws_key_type: z.enum(['ak_sk', 'api_key']).optional(), // AWS specific
    azure_responses_version: z.string().optional(), // Azure specific
    // Field passthrough controls (stored in settings JSON)
    allow_service_tier: z.boolean().optional(), // OpenAI/Anthropic
    conversation_log_enabled: z.boolean().optional(),
    disable_store: z.boolean().optional(), // OpenAI only
    allow_safety_identifier: z.boolean().optional(), // OpenAI only
    allow_include_obfuscation: z.boolean().optional(), // OpenAI: include usage obfuscation
    allow_inference_geo: z.boolean().optional(), // OpenAI/Anthropic: inference geography
    allow_speed: z.boolean().optional(), // Anthropic: speed mode control
    claude_beta_query: z.boolean().optional(), // Anthropic: beta query passthrough
    disable_task_polling_sleep: z.boolean().optional(),
    // Upstream model update settings (stored in settings JSON)
    upstream_model_update_check_enabled: z.boolean().optional(),
    upstream_model_update_auto_sync_enabled: z.boolean().optional(),
    upstream_model_update_ignored_models: z.string().optional(),
  })
  .superRefine((values, ctx) => {
    if (
      values.auto_disable_minimum_sample_size > values.auto_disable_sample_size
    ) {
      addRequiredIssue(
        ctx,
        'auto_disable_minimum_sample_size',
        'Minimum sample size cannot exceed sample size'
      )
    }
  })
  .superRefine((data, ctx) => {
    if (data.agent_header_preset) {
      const headers = parseAgentHeaderDefaults(data.agent_header_defaults)
      if (
        !headers ||
        !Object.entries(headers).some(
          ([name, value]) =>
            name.trim().toLowerCase() === 'user-agent' && value.trim()
        )
      ) {
        addRequiredIssue(
          ctx,
          'agent_header_defaults',
          'Default client headers must include User-Agent'
        )
      }
    }

    if (!data.multi_key_auto_disable_use_global) {
      const temporaryRules = parseHttpStatusCodeRules(
        data.multi_key_temporary_status_codes
      )
      const persistentRules = parseHttpStatusCodeRules(
        data.multi_key_persistent_status_codes
      )
      if (!temporaryRules.ok) {
        addRequiredIssue(
          ctx,
          'multi_key_temporary_status_codes',
          'Invalid HTTP status code rules'
        )
      }
      if (!persistentRules.ok) {
        addRequiredIssue(
          ctx,
          'multi_key_persistent_status_codes',
          'Invalid HTTP status code rules'
        )
      }
      if (
        temporaryRules.ok &&
        persistentRules.ok &&
        temporaryRules.ranges.some((temporaryRange) =>
          persistentRules.ranges.some(
            (persistentRange) =>
              temporaryRange.start <= persistentRange.end &&
              persistentRange.start <= temporaryRange.end
          )
        )
      ) {
        addRequiredIssue(
          ctx,
          'multi_key_persistent_status_codes',
          'Temporary and persistent status code rules cannot overlap'
        )
      }
    }

    const modelPrompts = Object.entries(data.model_system_prompts || {})
    if (modelPrompts.length > MAX_MODEL_SYSTEM_PROMPT_ENTRIES) {
      addRequiredIssue(
        ctx,
        'model_system_prompts',
        'Model system prompt entries cannot exceed 256'
      )
    }
    for (const [model, prompt] of modelPrompts) {
      if (!model.trim() || model !== model.trim() || model.length > 255) {
        addRequiredIssue(
          ctx,
          'model_system_prompts',
          'Model system prompt contains an invalid model name'
        )
        break
      }
      if (!prompt.trim()) {
        addRequiredIssue(
          ctx,
          'model_system_prompts',
          'System prompt is required'
        )
        break
      }
      if (
        new TextEncoder().encode(prompt).length > MAX_MODEL_SYSTEM_PROMPT_BYTES
      ) {
        addRequiredIssue(
          ctx,
          'model_system_prompts',
          'Model system prompt cannot exceed 64 KiB'
        )
        break
      }
    }

    const contextFallbacksError = getContextFallbacksError(
      data.model_context_fallbacks
    )
    if (contextFallbacksError) {
      addRequiredIssue(ctx, 'model_context_fallbacks', contextFallbacksError)
    }

    const protocolPolicyError = getProtocolPolicyError(data.protocol_policy)
    if (protocolPolicyError) {
      addRequiredIssue(ctx, 'protocol_policy', protocolPolicyError)
    }
    if (data.protocol_policy?.trim() && data.type !== 1) {
      addRequiredIssue(
        ctx,
        'protocol_policy',
        'Protocol policy is available for standard compatible channels'
      )
    }
    if (data.protocol_policy?.trim() && data.pass_through_body_enabled) {
      try {
        const policy = JSON.parse(data.protocol_policy)
        if (policy.auto_convert === true) {
          addRequiredIssue(
            ctx,
            'protocol_policy',
            'Auto conversion conflicts with request body pass-through'
          )
        }
        const allProfiles = [
          policy.native,
          ...Object.values(policy.model_overrides || {}).map(
            (profile: unknown) =>
              isJsonObjectValue(profile)
                ? (profile.overrides ?? profile.native)
                : undefined
          ),
        ]
        const hasNormalizedCapability = allProfiles.some(
          (profile) =>
            isJsonObjectValue(profile) &&
            Object.values(profile).some(
              (capability) =>
                isJsonObjectValue(capability) &&
                capability.mode === 'normalized'
            )
        )
        if (hasNormalizedCapability) {
          addRequiredIssue(
            ctx,
            'protocol_policy',
            'Compatible normalization conflicts with request body pass-through'
          )
        }
      } catch {
        // Invalid JSON is reported by the protocol policy validator.
      }
    }

    if (
      new TextEncoder().encode(buildSettingJSON(data)).length >
      MAX_CHANNEL_SETTING_BYTES
    ) {
      let settingErrorField = 'system_prompt'
      if (modelPrompts.length > 0) {
        settingErrorField = 'model_system_prompts'
      } else if (Object.keys(data.model_input_modalities || {}).length > 0) {
        settingErrorField = 'model_input_modalities'
      } else if (data.model_context_fallbacks?.trim()) {
        settingErrorField = 'model_context_fallbacks'
      } else if (data.protocol_policy?.trim()) {
        settingErrorField = 'protocol_policy'
      }
      addRequiredIssue(
        ctx,
        settingErrorField,
        'Channel settings cannot exceed 64 KiB'
      )
    }

    if ([3, 8, 36, 45].includes(data.type) && !data.base_url?.trim()) {
      addRequiredIssue(
        ctx,
        'base_url',
        'Base URL is required for this channel type'
      )
    }

    if (data.type === CHANNEL_TYPE_ADVANCED_CUSTOM) {
      const advancedCustomConfig = parseAdvancedCustomConfig(
        data.advanced_custom
      )
      const advancedCustomError =
        validateAdvancedCustomConfig(advancedCustomConfig)
      if (advancedCustomError) {
        addRequiredIssue(ctx, 'advanced_custom', advancedCustomError.message)
      }
      if (
        advancedCustomConfigUsesRelativeUpstreamPath(advancedCustomConfig) &&
        !data.base_url?.trim()
      ) {
        addRequiredIssue(
          ctx,
          'base_url',
          'Base URL is required when an advanced route uses an upstream path'
        )
      }
    }

    if ([3, 18, 21, 39, 41, 49].includes(data.type) && !data.other?.trim()) {
      addRequiredIssue(
        ctx,
        'other',
        'This channel type requires additional configuration'
      )
    }

    if (data.type === 57) {
      if (data.multi_key_mode && data.multi_key_mode !== 'single') {
        addRequiredIssue(
          ctx,
          'multi_key_mode',
          'Codex channels do not support batch creation'
        )
      }
      if (data.key?.trim() && !isCodexCredential(data.key)) {
        addRequiredIssue(
          ctx,
          'key',
          'Codex credential must be a JSON object with access_token and account_id'
        )
      }
    }

    if (
      data.type === 41 &&
      data.vertex_key_type === 'json' &&
      data.key?.trim() &&
      !isVertexJsonKey(data.key)
    ) {
      addRequiredIssue(
        ctx,
        'key',
        'Vertex AI service account key must be valid JSON'
      )
    }

    if (
      data.type === 41 &&
      data.vertex_key_type === 'api_key' &&
      data.multi_key_mode &&
      data.multi_key_mode !== 'single'
    ) {
      addRequiredIssue(
        ctx,
        'multi_key_mode',
        'Vertex AI API Key mode does not support batch creation'
      )
    }
  })

export type ChannelFormValues = z.infer<typeof channelFormSchema>

// ============================================================================
// Default Form Values
// ============================================================================

export const CHANNEL_FORM_DEFAULT_VALUES: ChannelFormValues = {
  name: '',
  type: 1,
  base_url: '',
  key: '',
  key_concurrency_limit: 0,
  openai_organization: '',
  models: '',
  group: ['default'],
  model_mapping: '',
  priority: 0,
  weight: 0,
  test_model: '',
  auto_ban: 1,
  auto_disable_use_global: true,
  auto_disable_sample_size: 20,
  auto_disable_minimum_sample_size: 3,
  auto_disable_error_rate_percent: 80,
  auto_disable_disable_minutes: 10,
  multi_key_auto_disable_use_global: true,
  multi_key_temporary_status_codes: '429',
  multi_key_persistent_status_codes: '401',
  multi_key_temporary_disable_minutes: 10,
  status: CHANNEL_STATUS.ENABLED,
  status_code_mapping: '',
  tag: '',
  remark: '',
  setting: '',
  param_override: '',
  header_override: '',
  settings: '{}',
  other: '',
  multi_key_mode: 'single',
  multi_key_type: 'random',
  batch_add_set_key_prefix_2_name: false,
  key_mode: 'append',
  // Channel extra settings
  force_format: false,
  thinking_to_content: false,
  proxy: '',
  pass_through_body_enabled: false,
  system_prompt: '',
  system_prompt_override: false,
  model_system_prompts: {},
  model_input_modalities: {},
  model_context_fallbacks: '',
  protocol_policy: '',
  history_turn_limit: 0,
  // Type-specific settings
  is_enterprise_account: false,
  vertex_key_type: 'json',
  aws_key_type: 'ak_sk',
  azure_responses_version: '',
  // Field passthrough controls
  allow_service_tier: false,
  conversation_log_enabled: false,
  disable_store: false,
  allow_safety_identifier: false,
  allow_include_obfuscation: false,
  allow_inference_geo: false,
  allow_speed: false,
  claude_beta_query: false,
  disable_task_polling_sleep: false,
  upstream_model_update_check_enabled: false,
  upstream_model_update_auto_sync_enabled: false,
  upstream_model_update_ignored_models: '',
  advanced_custom: '',
}

// ============================================================================
// Transform Functions
// ============================================================================

/**
 * Check whether the channel has at least one effective system prompt.
 */
export function hasConfiguredSystemPrompt(
  systemPrompt: string | undefined,
  modelSystemPrompts: Record<string, string> | undefined
): boolean {
  if (systemPrompt?.trim()) return true
  return Object.values(modelSystemPrompts || {}).some(
    (prompt) => typeof prompt === 'string' && Boolean(prompt.trim())
  )
}

/**
 * Transform Channel from API to Form default values
 */
export function transformChannelToFormDefaults(
  channel: Channel
): ChannelFormValues {
  // Parse channel extra settings from setting field
  let extraSettings = {
    agent_header_preset: '' as '' | 'codex' | 'claude',
    agent_header_defaults: '',
    force_format: false,
    thinking_to_content: false,
    proxy: '',
    pass_through_body_enabled: false,
    system_prompt: '',
    system_prompt_override: false,
    model_system_prompts: {} as Record<string, string>,
    model_input_modalities: {} as ModelInputModalities,
    model_context_fallbacks: '',
    protocol_policy: '',
  }

  if (channel.setting) {
    try {
      const parsed = JSON.parse(channel.setting)
      const systemPrompt =
        typeof parsed.system_prompt === 'string' ? parsed.system_prompt : ''
      const modelSystemPrompts =
        parsed.model_system_prompts &&
        typeof parsed.model_system_prompts === 'object' &&
        !Array.isArray(parsed.model_system_prompts)
          ? parsed.model_system_prompts
          : {}
      const hasExplicitSystemPromptOverride =
        Object.hasOwn(parsed, 'system_prompt_override') &&
        typeof parsed.system_prompt_override === 'boolean'
      extraSettings = {
        agent_header_preset: ['codex', 'claude'].includes(
          parsed.agent_header_preset?.client
        )
          ? parsed.agent_header_preset.client
          : '',
        agent_header_defaults: parsed.agent_header_preset?.headers
          ? JSON.stringify(parsed.agent_header_preset.headers, null, 2)
          : '',
        force_format: parsed.force_format || false,
        thinking_to_content: parsed.thinking_to_content || false,
        proxy: parsed.proxy || '',
        pass_through_body_enabled: parsed.pass_through_body_enabled || false,
        system_prompt: systemPrompt,
        system_prompt_override: hasExplicitSystemPromptOverride
          ? parsed.system_prompt_override
          : hasConfiguredSystemPrompt(systemPrompt, modelSystemPrompts),
        model_system_prompts: modelSystemPrompts,
        model_input_modalities: parseModelInputModalities(
          parsed.model_input_modalities
        ),
        model_context_fallbacks:
          parsed.model_context_fallbacks &&
          typeof parsed.model_context_fallbacks === 'object' &&
          !Array.isArray(parsed.model_context_fallbacks)
            ? JSON.stringify(parsed.model_context_fallbacks, null, 2)
            : '',
        protocol_policy:
          parsed.protocol_policy &&
          typeof parsed.protocol_policy === 'object' &&
          !Array.isArray(parsed.protocol_policy)
            ? JSON.stringify(parsed.protocol_policy, null, 2)
            : '',
      }
    } catch (error) {
      // eslint-disable-next-line no-console
      console.error('Failed to parse channel setting:', error)
    }
  }

  // Parse type-specific settings from settings field
  let historyTurnLimit = 0
  let vertexKeyType: 'json' | 'api_key' = 'json'
  let azureResponsesVersion = ''
  let isEnterpriseAccount = false
  let awsKeyType: 'ak_sk' | 'api_key' = 'ak_sk'
  let allowServiceTier = false
  let disableStore = false
  let allowSafetyIdentifier = false
  let allowIncludeObfuscation = false
  let allowInferenceGeo = false
  let conversationLogEnabled = false
  let allowSpeed = false
  let claudeBetaQuery = false
  let disableTaskPollingSleep = false
  let upstreamModelUpdateCheckEnabled = false
  let upstreamModelUpdateAutoSyncEnabled = false
  let upstreamModelUpdateIgnoredModels = ''
  let advancedCustom = ''
  let autoDisableUseGlobal = true
  let autoDisableSampleSize = 20
  let autoDisableMinimumSampleSize = 3
  let autoDisableErrorRatePercent = 80
  let autoDisableDisableMinutes = 10
  let multiKeyAutoDisableUseGlobal = true
  let multiKeyTemporaryStatusCodes = '429'
  let multiKeyPersistentStatusCodes = '401'
  let multiKeyTemporaryDisableMinutes = 10

  if (channel.settings) {
    try {
      const parsed = JSON.parse(channel.settings)
      historyTurnLimit = parsed.history_turn_limit ?? 0
      vertexKeyType = parsed.vertex_key_type || 'json'
      azureResponsesVersion = parsed.azure_responses_version || ''
      isEnterpriseAccount = parsed.openrouter_enterprise === true
      awsKeyType = parsed.aws_key_type || 'ak_sk'
      allowServiceTier = parsed.allow_service_tier === true
      conversationLogEnabled = parsed.conversation_log_enabled === true
      disableStore = parsed.disable_store === true
      allowSafetyIdentifier = parsed.allow_safety_identifier === true
      allowIncludeObfuscation = parsed.allow_include_obfuscation === true
      allowInferenceGeo = parsed.allow_inference_geo === true
      allowSpeed = parsed.allow_speed === true
      claudeBetaQuery = parsed.claude_beta_query === true
      disableTaskPollingSleep = parsed.disable_task_polling_sleep === true
      upstreamModelUpdateCheckEnabled =
        parsed.upstream_model_update_check_enabled === true
      upstreamModelUpdateAutoSyncEnabled =
        parsed.upstream_model_update_auto_sync_enabled === true
      upstreamModelUpdateIgnoredModels = Array.isArray(
        parsed.upstream_model_update_ignored_models
      )
        ? parsed.upstream_model_update_ignored_models.join(',')
        : ''
      if (parsed.advanced_custom) {
        advancedCustom = stringifyAdvancedCustomConfig(parsed.advanced_custom)
      }
      const autoDisableOverride = parsed.auto_disable_override
      if (
        autoDisableOverride &&
        typeof autoDisableOverride === 'object' &&
        !Array.isArray(autoDisableOverride) &&
        Number.isInteger(autoDisableOverride.sample_size) &&
        Number.isInteger(autoDisableOverride.minimum_sample_size) &&
        Number.isInteger(autoDisableOverride.error_rate_percent) &&
        Number.isInteger(autoDisableOverride.disable_minutes)
      ) {
        autoDisableUseGlobal = false
        autoDisableSampleSize = Number(autoDisableOverride.sample_size)
        autoDisableMinimumSampleSize = Number(
          autoDisableOverride.minimum_sample_size
        )
        autoDisableErrorRatePercent = Number(
          autoDisableOverride.error_rate_percent ?? 80
        )
        autoDisableDisableMinutes = Number(
          autoDisableOverride.disable_minutes ?? 10
        )
      }
      const multiKeyAutoDisableOverride = parsed.multi_key_auto_disable_override
      if (
        multiKeyAutoDisableOverride &&
        typeof multiKeyAutoDisableOverride === 'object' &&
        !Array.isArray(multiKeyAutoDisableOverride)
      ) {
        multiKeyAutoDisableUseGlobal = false
        multiKeyTemporaryStatusCodes = String(
          multiKeyAutoDisableOverride.temporary_status_codes ?? '429'
        )
        multiKeyPersistentStatusCodes = String(
          multiKeyAutoDisableOverride.persistent_status_codes ?? '401'
        )
        multiKeyTemporaryDisableMinutes = Number(
          multiKeyAutoDisableOverride.temporary_disable_minutes ?? 10
        )
      }
    } catch (error) {
      // eslint-disable-next-line no-console
      console.error('Failed to parse channel settings:', error)
    }
  }

  return {
    name: channel.name || '',
    type: channel.type,
    base_url: channel.base_url || '',
    key: '', // Never populate key from backend for security
    key_concurrency_limit: channel.channel_info?.key_concurrency_limit ?? 0,
    openai_organization: channel.openai_organization || '',
    models: channel.models || '',
    group: parseGroups(channel.group || 'default'),
    model_mapping: channel.model_mapping || '',
    priority: channel.priority || 0,
    weight: channel.weight || 0,
    test_model: channel.test_model || '',
    auto_ban: channel.auto_ban ?? 1,
    auto_disable_use_global: autoDisableUseGlobal,
    auto_disable_sample_size: autoDisableSampleSize,
    auto_disable_minimum_sample_size: autoDisableMinimumSampleSize,
    auto_disable_error_rate_percent: autoDisableErrorRatePercent,
    auto_disable_disable_minutes: autoDisableDisableMinutes,
    multi_key_auto_disable_use_global: multiKeyAutoDisableUseGlobal,
    multi_key_temporary_status_codes: multiKeyTemporaryStatusCodes,
    multi_key_persistent_status_codes: multiKeyPersistentStatusCodes,
    multi_key_temporary_disable_minutes: multiKeyTemporaryDisableMinutes,
    status: channel.status,
    status_code_mapping: channel.status_code_mapping || '',
    tag: channel.tag || '',
    remark: channel.remark || '',
    setting: channel.setting || '',
    param_override: channel.param_override || '',
    header_override: channel.header_override || '',
    settings: channel.settings || '{}',
    other: channel.other || '',
    multi_key_mode: 'single',
    multi_key_type: channel.channel_info.multi_key_mode || 'random',
    batch_add_set_key_prefix_2_name: false,
    key_mode: 'append', // Default to append mode for editing multi-key channels
    // Channel extra settings
    ...extraSettings,
    history_turn_limit: historyTurnLimit,
    // Type-specific settings
    is_enterprise_account: isEnterpriseAccount,
    vertex_key_type: vertexKeyType,
    azure_responses_version: azureResponsesVersion,
    aws_key_type: awsKeyType,
    allow_service_tier: allowServiceTier,
    conversation_log_enabled: conversationLogEnabled,
    disable_store: disableStore,
    allow_include_obfuscation: allowIncludeObfuscation,
    allow_inference_geo: allowInferenceGeo,
    allow_speed: allowSpeed,
    claude_beta_query: claudeBetaQuery,
    disable_task_polling_sleep: disableTaskPollingSleep,
    allow_safety_identifier: allowSafetyIdentifier,
    upstream_model_update_check_enabled: upstreamModelUpdateCheckEnabled,
    upstream_model_update_auto_sync_enabled: upstreamModelUpdateAutoSyncEnabled,
    upstream_model_update_ignored_models: upstreamModelUpdateIgnoredModels,
    advanced_custom: advancedCustom,
  }
}

/**
 * Build the setting JSON string from form extra settings
 */
function buildSettingJSON(formData: ChannelFormValues): string {
  const settingObj: Record<string, unknown> = {
    force_format: formData.force_format || false,
    thinking_to_content: formData.thinking_to_content || false,
    proxy: formData.proxy || '',
    pass_through_body_enabled: formData.pass_through_body_enabled || false,
    system_prompt: formData.system_prompt || '',
    system_prompt_override: formData.system_prompt_override || false,
  }
  if (formData.agent_header_preset) {
    settingObj.agent_header_preset = {
      client: formData.agent_header_preset,
      headers: parseAgentHeaderDefaults(formData.agent_header_defaults) || {},
    }
  }
  if (Object.keys(formData.model_system_prompts || {}).length > 0) {
    settingObj.model_system_prompts = formData.model_system_prompts
  }
  const modelInputModalities = filterModelInputModalitiesForModels(
    formData.model_input_modalities || {},
    parseModels(formData.models)
  )
  if (Object.keys(modelInputModalities).length > 0) {
    settingObj.model_input_modalities = modelInputModalities
  }
  if (formData.model_context_fallbacks?.trim()) {
    try {
      const rules = JSON.parse(formData.model_context_fallbacks)
      if (isJsonObjectValue(rules) && Object.keys(rules).length > 0) {
        settingObj.model_context_fallbacks = rules
      }
    } catch {
      // The form validator reports invalid drafts before submission.
    }
  }
  if (formData.protocol_policy?.trim()) {
    try {
      const policy = JSON.parse(formData.protocol_policy)
      if (isJsonObjectValue(policy)) {
        settingObj.protocol_policy = policy
      }
    } catch {
      // The form validator reports invalid drafts before submission.
    }
  }
  return JSON.stringify(settingObj)
}

/**
 * Build the settings JSON string (for type-specific config like vertex_key_type)
 */
function buildSettingsJSON(formData: ChannelFormValues): string {
  let settingsObj: Record<string, unknown> = {}

  // Try to parse existing settings first
  if (formData.settings && formData.settings !== '{}') {
    try {
      settingsObj = JSON.parse(formData.settings)
    } catch (error) {
      // eslint-disable-next-line no-console
      console.error('Failed to parse existing settings:', error)
    }
  }

  settingsObj.history_turn_limit = formData.history_turn_limit ?? 0

  if (formData.auto_disable_use_global) {
    delete settingsObj.auto_disable_override
  } else {
    settingsObj.auto_disable_override = {
      sample_size: formData.auto_disable_sample_size,
      minimum_sample_size: formData.auto_disable_minimum_sample_size,
      error_rate_percent: formData.auto_disable_error_rate_percent,
      disable_minutes: formData.auto_disable_disable_minutes,
    }
  }

  if (formData.multi_key_auto_disable_use_global) {
    delete settingsObj.multi_key_auto_disable_override
  } else {
    settingsObj.multi_key_auto_disable_override = {
      temporary_status_codes: parseHttpStatusCodeRules(
        formData.multi_key_temporary_status_codes
      ).normalized,
      persistent_status_codes: parseHttpStatusCodeRules(
        formData.multi_key_persistent_status_codes
      ).normalized,
      temporary_disable_minutes: formData.multi_key_temporary_disable_minutes,
    }
  }

  // Add vertex_key_type for Vertex AI channels (type 41)
  if (formData.type === 41) {
    settingsObj.vertex_key_type = formData.vertex_key_type || 'json'
  } else if ('vertex_key_type' in settingsObj) {
    delete settingsObj.vertex_key_type
  }

  // Add azure_responses_version for Azure channels (type 3)
  if (formData.type === 3 && formData.azure_responses_version) {
    settingsObj.azure_responses_version = formData.azure_responses_version
  } else if ('azure_responses_version' in settingsObj) {
    delete settingsObj.azure_responses_version
  }

  // Add enterprise account setting for OpenRouter (type 20)
  if (formData.type === 20) {
    settingsObj.openrouter_enterprise = formData.is_enterprise_account === true
  } else if ('openrouter_enterprise' in settingsObj) {
    delete settingsObj.openrouter_enterprise
  }

  // Add aws_key_type for AWS channels (type 33)
  if (formData.type === 33) {
    settingsObj.aws_key_type = formData.aws_key_type || 'ak_sk'
  } else if ('aws_key_type' in settingsObj) {
    delete settingsObj.aws_key_type
  }

  // Field passthrough controls:
  // - OpenAI (type 1) and Anthropic (type 14): allow_service_tier
  // - OpenAI only: disable_store, allow_safety_identifier
  settingsObj.conversation_log_enabled =
    formData.conversation_log_enabled === true

  if (formData.type === 1 || formData.type === 14 || formData.type === 57) {
    settingsObj.allow_service_tier = formData.allow_service_tier === true
  } else if ('allow_service_tier' in settingsObj) {
    delete settingsObj.allow_service_tier
  }

  if (formData.type === 1 || formData.type === 57) {
    settingsObj.disable_store = formData.disable_store === true
    settingsObj.allow_safety_identifier =
      formData.allow_safety_identifier === true
    settingsObj.allow_include_obfuscation =
      formData.allow_include_obfuscation === true
    settingsObj.allow_inference_geo = formData.allow_inference_geo === true
  } else {
    if ('disable_store' in settingsObj) {
      delete settingsObj.disable_store
    }
    if ('allow_safety_identifier' in settingsObj) {
      delete settingsObj.allow_safety_identifier
    }
    if ('allow_include_obfuscation' in settingsObj) {
      delete settingsObj.allow_include_obfuscation
    }
    if (formData.type !== 14 && 'allow_inference_geo' in settingsObj) {
      delete settingsObj.allow_inference_geo
    }
  }

  // Anthropic (type 14): claude_beta_query, allow_inference_geo, allow_speed
  if (formData.type === 14) {
    settingsObj.allow_inference_geo = formData.allow_inference_geo === true
    settingsObj.allow_speed = formData.allow_speed === true
    settingsObj.claude_beta_query = formData.claude_beta_query === true
  } else {
    if ('allow_speed' in settingsObj) {
      delete settingsObj.allow_speed
    }
    if ('claude_beta_query' in settingsObj) {
      delete settingsObj.claude_beta_query
    }
  }

  settingsObj.disable_task_polling_sleep =
    formData.disable_task_polling_sleep === true

  // Upstream model update settings (for model-fetchable channel types)
  if (MODEL_FETCHABLE_TYPES.has(formData.type)) {
    settingsObj.upstream_model_update_check_enabled =
      formData.upstream_model_update_check_enabled === true
    settingsObj.upstream_model_update_auto_sync_enabled =
      settingsObj.upstream_model_update_check_enabled === true &&
      formData.upstream_model_update_auto_sync_enabled === true
    settingsObj.upstream_model_update_ignored_models = [
      ...new Set(
        String(formData.upstream_model_update_ignored_models || '')
          .split(',')
          .map((model) => model.trim())
          .filter(Boolean)
      ),
    ]
    if (
      !Array.isArray(settingsObj.upstream_model_update_last_detected_models) ||
      settingsObj.upstream_model_update_check_enabled !== true
    ) {
      settingsObj.upstream_model_update_last_detected_models = []
    }
    if (typeof settingsObj.upstream_model_update_last_check_time !== 'number') {
      settingsObj.upstream_model_update_last_check_time = 0
    }
  }

  if (formData.type === CHANNEL_TYPE_ADVANCED_CUSTOM) {
    const advancedCustomConfig = parseAdvancedCustomConfig(
      formData.advanced_custom
    )
    if (advancedCustomConfig) {
      settingsObj.advanced_custom = advancedCustomConfig
    }
  } else if ('advanced_custom' in settingsObj) {
    delete settingsObj.advanced_custom
  }

  return JSON.stringify(settingsObj)
}

function normalizeBaseUrl(value: string | undefined): string {
  return String(value || '')
    .trim()
    .replace(/\/+$/, '')
}

/**
 * Transform form data to API payload for creating channel
 */
export function transformFormDataToCreatePayload(formData: ChannelFormValues): {
  mode: 'single' | 'batch' | 'multi_to_single'
  multi_key_mode?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
  channel: ChannelWritePayload
} {
  const mode = formData.multi_key_mode || 'single'

  const channel: ChannelWritePayload = {
    name: formData.name,
    type: formData.type,
    base_url: normalizeBaseUrl(formData.base_url) || null,
    key: formData.key,
    channel_info: { key_concurrency_limit: formData.key_concurrency_limit },
    openai_organization: formData.openai_organization || null,
    models: formData.models,
    group: formatGroups(formData.group),
    model_mapping: formData.model_mapping || null,
    priority: formData.priority || null,
    weight: formData.weight || null,
    test_model: formData.test_model || null,
    auto_ban: formData.auto_ban ?? 1,
    status: formData.status,
    status_code_mapping: formData.status_code_mapping || null,
    tag: formData.tag || null,
    remark: formData.remark || '',
    setting: buildSettingJSON(formData),
    param_override: formData.param_override || null,
    header_override: formData.header_override || null,
    settings: buildSettingsJSON(formData),
    other: formData.other || '',
  }

  // Clean up empty strings to null for optional fields
  Object.keys(channel).forEach((key) => {
    if (channel[key as keyof typeof channel] === '') {
      ;(channel as Record<string, unknown>)[key] = null
    }
  })

  return {
    mode,
    multi_key_mode:
      mode === 'multi_to_single' ? formData.multi_key_type : undefined,
    batch_add_set_key_prefix_2_name:
      mode === 'batch' ? formData.batch_add_set_key_prefix_2_name : undefined,
    channel,
  }
}

/**
 * Transform form data to API payload for updating channel
 */
export function transformFormDataToUpdatePayload(
  formData: ChannelFormValues,
  channelId: number,
  isMultiKeyChannel = false
): UpdateChannelRequest {
  const payload: UpdateChannelRequest = {
    id: channelId,
    channel_info: { key_concurrency_limit: formData.key_concurrency_limit },
    name: formData.name,
    type: formData.type,
    base_url: normalizeBaseUrl(formData.base_url) || null,
    openai_organization: formData.openai_organization || null,
    models: formData.models,
    group: formatGroups(formData.group),
    model_mapping: formData.model_mapping || null,
    priority: formData.priority ?? 0,
    weight: formData.weight ?? 0,
    test_model: formData.test_model || null,
    auto_ban: formData.auto_ban ?? 1,
    status_code_mapping: formData.status_code_mapping || null,
    tag: formData.tag || null,
    remark: formData.remark || '',
    setting: buildSettingJSON(formData),
    param_override: formData.param_override || null,
    header_override: formData.header_override || null,
    settings: buildSettingsJSON(formData),
    other: formData.other || '',
  }

  // Only include key if it was changed (not empty)
  if (formData.key && formData.key.trim()) {
    payload.key = formData.key

    const isConvertingToMultiKey =
      !isMultiKeyChannel && formData.multi_key_mode === 'multi_to_single'
    if (isMultiKeyChannel || isConvertingToMultiKey) {
      payload.key_mode = formData.key_mode || 'append'
    }
    if (isConvertingToMultiKey) {
      payload.multi_key_mode = formData.multi_key_type || 'random'
    }
  }

  // Clean up empty strings to null for optional fields
  Object.keys(payload).forEach((key) => {
    if (payload[key as keyof typeof payload] === '') {
      ;(payload as Record<string, unknown>)[key] = null
    }
  })

  // Send explicit empty strings for nullable fields so GORM updates can clear them.
  payload.base_url = normalizeBaseUrl(formData.base_url) || ''
  payload.openai_organization = formData.openai_organization || ''
  payload.test_model = formData.test_model || ''
  payload.tag = formData.tag || ''
  payload.remark = formData.remark || ''
  payload.model_mapping = formData.model_mapping || ''
  payload.status_code_mapping = formData.status_code_mapping || ''
  payload.param_override = formData.param_override || ''
  payload.header_override = formData.header_override || ''

  return payload
}

/** Build the complete channel snapshot used by one unsaved protocol probe batch. */
export function transformFormDataToNativeProbeDraft(
  formData: ChannelFormValues,
  channelId?: number
): ChannelNativeProbeDraft {
  if (channelId) {
    return {
      channel_id: channelId,
      channel: transformFormDataToUpdatePayload(formData, channelId),
    }
  }
  return {
    channel: transformFormDataToCreatePayload(formData).channel,
  }
}

// ============================================================================
// Validation Helpers
// ============================================================================

/**
 * Validate JSON string
 */
export function validateJSON(value: string): boolean {
  if (!value || value.trim() === '') return true
  try {
    JSON.parse(value)
    return true
  } catch {
    return false
  }
}

/**
 * Validate model mapping format
 */
export function validateModelMapping(value: string): boolean {
  if (!value || value.trim() === '') return true
  return validateJSON(value)
}

/**
 * Parse models string to array
 */
export function parseModels(models: string): string[] {
  if (!models) return []
  return models
    .split(',')
    .map((m) => m.trim())
    .filter((m) => m.length > 0)
}

/**
 * Parse groups string to array
 */
export function parseGroups(groups: string): string[] {
  if (!groups) return []
  return groups
    .split(',')
    .map((g) => g.trim())
    .filter((g) => g.length > 0)
}

/**
 * Format models array to string
 */
export function formatModels(models: string[]): string {
  return models.join(',')
}

/**
 * Format groups array to string
 */
export function formatGroups(groups: string[]): string {
  return groups.join(',')
}
