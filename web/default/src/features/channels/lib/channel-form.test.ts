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
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { channelSchema, type Channel } from '../types'
import {
  CHANNEL_FORM_DEFAULT_VALUES,
  channelFormSchema,
  transformChannelToFormDefaults,
  transformFormDataToCreatePayload,
  transformFormDataToNativeProbeDraft,
  transformFormDataToUpdatePayload,
} from './channel-form'
import { hasAdvancedSettingsErrors } from './channel-form-errors'

/**
 * Build the minimum complete channel fixture required by the form transformer.
 */
function createChannel(
  setting: Record<string, unknown>,
  models = 'gpt-4o-mini'
): Channel {
  return {
    id: 1,
    type: 1,
    key: '',
    openai_organization: null,
    test_model: null,
    status: 1,
    name: 'test channel',
    weight: 0,
    created_time: 0,
    test_time: 0,
    response_time: 0,
    base_url: null,
    other: '',
    balance: 0,
    balance_updated_time: 0,
    models,
    group: 'default',
    used_quota: 0,
    model_mapping: null,
    status_code_mapping: null,
    priority: 0,
    auto_ban: 1,
    other_info: '',
    tag: null,
    setting: JSON.stringify(setting),
    param_override: null,
    header_override: null,
    remark: '',
    max_input_tokens: 0,
    channel_info: {
      is_multi_key: false,
      multi_key_size: 0,
      multi_key_polling_index: 0,
      multi_key_mode: 'random',
      key_concurrency_limit: 0,
    },
    settings: '{}',
  }
}

describe('channel system prompt form defaults', () => {
  test('enables prepend for legacy settings with an effective prompt', () => {
    const channelDefault = transformChannelToFormDefaults(
      createChannel({ system_prompt: 'channel prompt' })
    )
    const modelSpecific = transformChannelToFormDefaults(
      createChannel({
        model_system_prompts: {
          'empty-model': '   ',
          'configured-model': 'model prompt',
        },
      })
    )

    assert.equal(channelDefault.system_prompt_override, true)
    assert.equal(modelSpecific.system_prompt_override, true)
  })

  test('preserves an explicitly disabled or enabled prepend setting', () => {
    const disabled = transformChannelToFormDefaults(
      createChannel({
        system_prompt: 'channel prompt',
        system_prompt_override: false,
      })
    )
    const enabled = transformChannelToFormDefaults(
      createChannel({
        system_prompt: 'channel prompt',
        system_prompt_override: true,
      })
    )

    assert.equal(disabled.system_prompt_override, false)
    assert.equal(enabled.system_prompt_override, true)
  })

  test('keeps prepend disabled when legacy settings contain no effective prompt', () => {
    const defaults = transformChannelToFormDefaults(
      createChannel({
        system_prompt: '   ',
        model_system_prompts: { 'empty-model': '' },
      })
    )

    assert.equal(defaults.system_prompt_override, false)
  })

  test('persists the explicit prepend value in the channel setting payload', () => {
    const result = transformFormDataToCreatePayload({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key',
      models: 'gpt-4o-mini',
      system_prompt: 'channel prompt',
      system_prompt_override: false,
    })
    assert.equal(typeof result.channel.setting, 'string')
    const setting = JSON.parse(String(result.channel.setting))

    assert.equal(setting.system_prompt, 'channel prompt')
    assert.equal(setting.system_prompt_override, false)
  })
})

describe('channel temporary auto-disable overrides', () => {
  test('inherits global settings by default', () => {
    const payload = transformFormDataToCreatePayload({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key',
      models: 'MODEL_A',
    })
    const settings = JSON.parse(String(payload.channel.settings))

    assert.equal(Object.hasOwn(settings, 'auto_disable_override'), false)
    assert.equal(CHANNEL_FORM_DEFAULT_VALUES.auto_ban, 1)
  })

  test('restores and persists a complete channel override', () => {
    const channel = createChannel({})
    channel.settings = JSON.stringify({
      auto_disable_override: {
        sample_size: 5,
        minimum_sample_size: 3,
        error_rate_percent: 70,
        disable_minutes: 30,
      },
    })

    const defaults = transformChannelToFormDefaults(channel)
    assert.equal(defaults.auto_disable_use_global, false)
    assert.equal(defaults.auto_disable_sample_size, 5)
    assert.equal(defaults.auto_disable_minimum_sample_size, 3)
    assert.equal(defaults.auto_disable_error_rate_percent, 70)
    assert.equal(defaults.auto_disable_disable_minutes, 30)

    const payload = transformFormDataToUpdatePayload(defaults, channel.id)
    const settings = JSON.parse(String(payload.settings))
    assert.deepEqual(settings.auto_disable_override, {
      sample_size: 5,
      minimum_sample_size: 3,
      error_rate_percent: 70,
      disable_minutes: 30,
    })
  })
})

describe('channel multi-key auto-disable overrides', () => {
  test('inherits global settings by default', () => {
    const payload = transformFormDataToCreatePayload({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key-a\ntest-key-b',
      models: 'MODEL_A',
      multi_key_mode: 'batch',
    })
    const settings = JSON.parse(String(payload.channel.settings))

    assert.equal(
      Object.hasOwn(settings, 'multi_key_auto_disable_override'),
      false
    )
  })

  test('restores, normalizes, and persists a channel override', () => {
    const channel = createChannel({})
    channel.channel_info.is_multi_key = true
    channel.settings = JSON.stringify({
      multi_key_auto_disable_override: {
        temporary_status_codes: '429, 500-501,501',
        persistent_status_codes: '401,403',
        temporary_disable_minutes: 30,
      },
    })

    const defaults = transformChannelToFormDefaults(channel)
    assert.equal(defaults.multi_key_auto_disable_use_global, false)
    assert.equal(defaults.multi_key_temporary_status_codes, '429, 500-501,501')
    assert.equal(defaults.multi_key_persistent_status_codes, '401,403')
    assert.equal(defaults.multi_key_temporary_disable_minutes, 30)

    const payload = transformFormDataToUpdatePayload(defaults, channel.id, true)
    const settings = JSON.parse(String(payload.settings))
    assert.deepEqual(settings.multi_key_auto_disable_override, {
      temporary_status_codes: '429,500-501',
      persistent_status_codes: '401,403',
      temporary_disable_minutes: 30,
    })
  })

  test('allows an empty rule list and rejects overlaps', () => {
    const emptyList = channelFormSchema.safeParse({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key-a\ntest-key-b',
      models: 'MODEL_A',
      multi_key_mode: 'batch',
      multi_key_auto_disable_use_global: false,
      multi_key_temporary_status_codes: '',
      multi_key_persistent_status_codes: '401',
    })
    assert.equal(emptyList.success, true)

    const overlap = channelFormSchema.safeParse({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key-a\ntest-key-b',
      models: 'MODEL_A',
      multi_key_mode: 'batch',
      multi_key_auto_disable_use_global: false,
      multi_key_temporary_status_codes: '429-431',
      multi_key_persistent_status_codes: '431',
    })
    assert.equal(overlap.success, false)
  })
})

describe('channel multi-key conversion payload', () => {
  test('adds append mode and strategy when converting a single-key channel', () => {
    const payload = transformFormDataToUpdatePayload(
      {
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'test channel',
        key: 'new-key-a\nnew-key-b',
        models: 'MODEL_A',
        multi_key_mode: 'multi_to_single',
        multi_key_type: 'polling',
        key_mode: 'append',
      },
      1,
      false
    )

    assert.equal(payload.key_mode, 'append')
    assert.equal(payload.multi_key_mode, 'polling')
  })

  test('keeps ordinary single-key updates free of multi-key fields', () => {
    const payload = transformFormDataToUpdatePayload(
      {
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'test channel',
        key: 'replacement-key',
        models: 'MODEL_A',
      },
      1,
      false
    )

    assert.equal(payload.key_mode, undefined)
    assert.equal(payload.multi_key_mode, undefined)
  })

  test('keeps the existing multi-key update mode', () => {
    const payload = transformFormDataToUpdatePayload(
      {
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'test channel',
        key: 'replacement-key-a\nreplacement-key-b',
        models: 'MODEL_A',
        key_mode: 'replace',
      },
      1,
      true
    )

    assert.equal(payload.key_mode, 'replace')
    assert.equal(payload.multi_key_mode, undefined)
  })
})

describe('channel protocol policy persistence', () => {
  test('persists and reloads an explicitly empty model override object', () => {
    const protocolPolicy = {
      native: { openai: { non_stream: true, stream: true } },
      model_overrides: {},
      auto_convert: true,
      max_quality: 'fair',
    }
    const payload = transformFormDataToUpdatePayload(
      {
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'test channel',
        models: 'MODEL_A',
        protocol_policy: JSON.stringify(protocolPolicy),
      },
      1
    )
    const setting = JSON.parse(String(payload.setting))
    const defaults = transformChannelToFormDefaults(
      createChannel(setting as Record<string, unknown>)
    )

    assert.deepEqual(setting.protocol_policy, protocolPolicy)
    assert.deepEqual(JSON.parse(defaults.protocol_policy || ''), protocolPolicy)
  })

  test('round-trips normalized mode and reasoning history without field loss', () => {
    const protocolPolicy = {
      native: { openai: { non_stream: true, stream: true } },
      model_overrides: {
        MODEL_A: {
          native: {
            anthropic: {
              non_stream: true,
              stream: true,
              mode: 'normalized',
              reasoning_history: 'strip',
            },
            'openai-response': {
              non_stream: true,
              stream: true,
              mode: 'normalized',
            },
          },
        },
      },
      auto_convert: true,
      max_quality: 'fair',
    }
    const payload = transformFormDataToUpdatePayload(
      {
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'test channel',
        models: 'MODEL_A',
        protocol_policy: JSON.stringify(protocolPolicy),
      },
      1
    )
    const setting = JSON.parse(String(payload.setting))
    const defaults = transformChannelToFormDefaults(
      createChannel(setting as Record<string, unknown>)
    )

    assert.deepEqual(setting.protocol_policy, protocolPolicy)
    assert.deepEqual(JSON.parse(defaults.protocol_policy || ''), protocolPolicy)
  })

  test('rejects unsupported normalized modes and pass-through conflicts', () => {
    const invalidMode = channelFormSchema.safeParse({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key',
      models: 'MODEL_A',
      protocol_policy: JSON.stringify({
        native: {
          openai: {
            non_stream: true,
            stream: true,
            mode: 'normalized',
          },
        },
        auto_convert: false,
        max_quality: 'fair',
      }),
    })
    assert.equal(invalidMode.success, false)

    const passThroughConflict = channelFormSchema.safeParse({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key',
      models: 'MODEL_A',
      pass_through_body_enabled: true,
      protocol_policy: JSON.stringify({
        native: {
          anthropic: {
            non_stream: true,
            stream: true,
            mode: 'normalized',
          },
        },
        auto_convert: false,
        max_quality: 'fair',
      }),
    })
    assert.equal(passThroughConflict.success, false)
  })
})

describe('channel model input modality persistence', () => {
  test('reloads channel overrides and preserves adjacent channel settings', () => {
    const defaults = transformChannelToFormDefaults(
      createChannel(
        {
          force_format: true,
          system_prompt: 'keep me',
          model_context_fallbacks: {
            MODEL_A: {
              source_context_window_tokens: 128000,
              fallback_model: 'MODEL_B',
              fallback_context_window_tokens: 256000,
              route_mode: 'same_channel',
            },
          },
          model_input_modalities: {
            VISION_MODEL: ['image', 'text'],
            TEXT_MODEL: ['text'],
          },
        },
        'VISION_MODEL,TEXT_MODEL'
      )
    )

    assert.deepEqual(defaults.model_input_modalities, {
      TEXT_MODEL: ['text'],
      VISION_MODEL: ['text', 'image'],
    })

    const payload = transformFormDataToUpdatePayload(defaults, 1)
    const setting = JSON.parse(String(payload.setting))
    assert.deepEqual(setting.model_input_modalities, {
      TEXT_MODEL: ['text'],
      VISION_MODEL: ['text', 'image'],
    })
    assert.equal(setting.force_format, true)
    assert.equal(setting.system_prompt, 'keep me')
    assert.equal(
      setting.model_context_fallbacks.MODEL_A.fallback_model,
      'MODEL_B'
    )
  })

  test('omits model_input_modalities after the final override is removed', () => {
    const payload = transformFormDataToCreatePayload({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'test channel',
      key: 'test-key',
      models: 'MODEL_A',
      model_input_modalities: {},
    })
    const setting = JSON.parse(String(payload.channel.setting))

    assert.equal(Object.hasOwn(setting, 'model_input_modalities'), false)
  })

  test('prunes declarations for models removed from the channel list', () => {
    const payload = transformFormDataToUpdatePayload(
      {
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'test channel',
        models: 'MODEL_A,model-a',
        model_mapping: '{"MODEL_A":"UPSTREAM_MODEL"}',
        model_input_modalities: {
          MODEL_A: ['image', 'text'],
          'model-a': ['text'],
          UPSTREAM_MODEL: ['text'],
          MODEL_B: ['text'],
        },
      },
      1
    )
    const setting = JSON.parse(String(payload.setting))

    assert.deepEqual(setting.model_input_modalities, {
      MODEL_A: ['text', 'image'],
      'model-a': ['text'],
    })
  })

  test('builds new and existing channel probe drafts from current form values', () => {
    const formData = {
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'draft channel',
      type: 1,
      key: 'draft-key',
      base_url: 'https://draft.example.com/',
      models: 'MODEL_A',
    }

    const createDraft = transformFormDataToNativeProbeDraft(formData)
    assert.equal(createDraft.channel_id, undefined)
    assert.equal(createDraft.channel.key, 'draft-key')
    assert.equal(createDraft.channel.base_url, 'https://draft.example.com')

    const updateDraft = transformFormDataToNativeProbeDraft(
      { ...formData, key: '' },
      42
    )
    assert.equal(updateDraft.channel_id, 42)
    assert.equal(Object.hasOwn(updateDraft.channel, 'key'), false)
    assert.equal(updateDraft.channel.base_url, 'https://draft.example.com')
  })
})

describe('channel history turn limit', () => {
  test('new and legacy channels default to disabled and save an explicit zero', () => {
    const channel = createChannel({})
    const values = transformChannelToFormDefaults(channel)
    assert.equal(CHANNEL_FORM_DEFAULT_VALUES.history_turn_limit, 0)
    assert.equal(values.history_turn_limit, 0)
    for (const payload of [
      transformFormDataToCreatePayload(values).channel,
      transformFormDataToUpdatePayload(values, channel.id),
    ]) {
      assert.equal(JSON.parse(String(payload.settings)).history_turn_limit, 0)
      assert.equal(
        Object.hasOwn(
          JSON.parse(String(payload.setting)),
          'history_turn_limit'
        ),
        false
      )
    }
  })

  test('create and update retain the channel limit and unrelated settings across reloads', () => {
    const channel = createChannel({ system_prompt: 'keep prompt' })
    channel.settings = JSON.stringify({
      history_turn_limit: 95,
      context_truncation: { enabled: true, max_input_tokens: 12000 },
      custom_setting: { keep: true },
    })
    const values = transformChannelToFormDefaults(channel)
    assert.equal(values.history_turn_limit, 95)
    for (const payload of [
      transformFormDataToCreatePayload(values).channel,
      transformFormDataToUpdatePayload(values, channel.id),
    ]) {
      assert.deepEqual(JSON.parse(String(payload.settings)).custom_setting, {
        keep: true,
      })
      assert.deepEqual(
        JSON.parse(String(payload.settings)).context_truncation,
        {
          enabled: true,
          max_input_tokens: 12000,
        }
      )
      assert.equal(
        JSON.parse(String(payload.setting)).system_prompt,
        'keep prompt'
      )
      const reloadedChannel = {
        ...channel,
        ...payload,
        channel_info: { ...channel.channel_info, ...payload.channel_info },
      }
      assert.equal(
        transformChannelToFormDefaults(reloadedChannel).history_turn_limit,
        95
      )
    }
    const disabled = transformFormDataToUpdatePayload(
      { ...values, history_turn_limit: 0 },
      channel.id
    )
    assert.equal(JSON.parse(String(disabled.settings)).history_turn_limit, 0)
  })

  test('accepts only integers from zero through ten thousand and locates invalid input in advanced settings', () => {
    for (const history_turn_limit of [0, 95, 10000]) {
      const result = channelFormSchema.safeParse({
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'History channel',
        key: 'key',
        models: 'model',
        history_turn_limit,
      })
      assert.equal(result.success, true)
    }
    for (const history_turn_limit of [
      -1,
      1.5,
      10001,
      Number.NaN,
      Infinity,
      '95',
    ]) {
      const result = channelFormSchema.safeParse({
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'History channel',
        key: 'key',
        models: 'model',
        history_turn_limit,
      })
      assert.equal(result.success, false)
      if (!result.success) {
        assert.ok(
          result.error.issues.some(
            (issue) => issue.path[0] === 'history_turn_limit'
          )
        )
      }
    }
    assert.equal(
      hasAdvancedSettingsErrors({ history_turn_limit: { type: 'manual' } }),
      true
    )
  })
})

describe('per-Key concurrency limit', () => {
  test('defaults legacy channel responses and new forms to unlimited', () => {
    const legacyResponse = {
      ...createChannel({}),
      channel_info: {
        is_multi_key: false,
        multi_key_size: 0,
        multi_key_polling_index: 0,
        multi_key_mode: 'random',
      },
    }

    const legacyChannel = channelSchema.parse(legacyResponse)

    assert.equal(legacyChannel.channel_info.key_concurrency_limit, 0)
    assert.equal(CHANNEL_FORM_DEFAULT_VALUES.key_concurrency_limit, 0)
    assert.equal(
      transformChannelToFormDefaults(legacyChannel).key_concurrency_limit,
      0
    )
  })

  test('loads and writes limits for single and multi-Key channels', () => {
    for (const isMultiKey of [false, true]) {
      const channel = createChannel({})
      channel.channel_info = {
        is_multi_key: isMultiKey,
        multi_key_size: 2,
        multi_key_polling_index: 3,
        multi_key_mode: 'polling',
        key_concurrency_limit: 8,
      }
      const values = transformChannelToFormDefaults(channel)

      assert.equal(values.key_concurrency_limit, 8)
      const createPayload = transformFormDataToCreatePayload({
        ...values,
        key: 'new-key',
      })
      assert.deepEqual(createPayload.channel.channel_info, {
        key_concurrency_limit: 8,
      })
      const updatePayload = transformFormDataToUpdatePayload(
        values,
        channel.id,
        isMultiKey
      )
      assert.deepEqual(updatePayload.channel_info, {
        key_concurrency_limit: 8,
      })
      assert.equal(Object.hasOwn(updatePayload, 'multi_key_mode'), false)
    }
  })

  test('saves zero when an existing limit is reset to unlimited', () => {
    const channel = createChannel({})
    channel.channel_info.key_concurrency_limit = 12
    const values = transformChannelToFormDefaults(channel)
    const updatePayload = transformFormDataToUpdatePayload(
      { ...values, key_concurrency_limit: 0 },
      channel.id
    )

    assert.deepEqual(updatePayload.channel_info, { key_concurrency_limit: 0 })
  })

  test('accepts only integer limits from zero through one million', () => {
    for (const key_concurrency_limit of [0, 1, 1_000_000]) {
      const result = channelFormSchema.safeParse({
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'Concurrency channel',
        key: 'key',
        models: 'model',
        key_concurrency_limit,
      })
      assert.equal(result.success, true)
    }

    for (const key_concurrency_limit of [-1, 1.5, 1_000_001]) {
      const result = channelFormSchema.safeParse({
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'Concurrency channel',
        key: 'key',
        models: 'model',
        key_concurrency_limit,
      })
      assert.equal(result.success, false)
      if (!result.success) {
        assert.ok(
          result.error.issues.some(
            (issue) => issue.path[0] === 'key_concurrency_limit'
          )
        )
      }
    }
  })
})

describe('agent header presets', () => {
  test('editing a channel preserves its customized preset and unrelated header override', () => {
    const channel = createChannel({
      agent_header_preset: {
        client: 'codex',
        headers: {
          'User-Agent': 'codex_cli_rs/0.180.0',
          originator: 'codex_cli_rs',
        },
      },
    })
    channel.header_override = '{"X-Custom":"kept"}'
    const values = transformChannelToFormDefaults(channel)
    assert.equal(values.agent_header_preset, 'codex')
    assert.equal(values.header_override, '{"X-Custom":"kept"}')
    const payload = transformFormDataToUpdatePayload(values, channel.id)
    assert.deepEqual(
      JSON.parse(payload.setting || '{}').agent_header_preset,
      JSON.parse(channel.setting || '{}').agent_header_preset
    )
    values.agent_header_preset = ''
    const cleared = transformFormDataToUpdatePayload(values, channel.id)
    assert.equal(
      JSON.parse(cleared.setting || '{}').agent_header_preset,
      undefined
    )
    assert.equal(cleared.header_override, '{"X-Custom":"kept"}')
  })

  test('a version warning does not block saving or rewrite either header', () => {
    const headers = { 'user-agent': 'custom/1.2.3', Version: '1.2.4' }
    const preset = { client: 'codex', headers }
    const channel = createChannel({ agent_header_preset: preset })
    const values = channelFormSchema.parse(
      transformChannelToFormDefaults(channel)
    )
    const payload = transformFormDataToUpdatePayload(values, channel.id)
    assert.deepEqual(
      JSON.parse(payload.setting || '{}').agent_header_preset,
      preset
    )
  })

  test('selected presets reject missing identity and invalid JSON drafts', () => {
    for (const defaults of ['{}', '{', '{"User-Agent":5}']) {
      const result = channelFormSchema.safeParse({
        ...CHANNEL_FORM_DEFAULT_VALUES,
        name: 'Preset channel',
        key: 'key',
        models: 'model',
        agent_header_preset: 'codex',
        agent_header_defaults: defaults,
      })
      assert.equal(result.success, false)
      if (!result.success) {
        assert.ok(
          result.error.issues.some(
            (issue) => issue.path[0] === 'agent_header_defaults'
          )
        )
      }
    }
  })
})
