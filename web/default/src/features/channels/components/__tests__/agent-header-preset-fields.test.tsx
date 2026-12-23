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
import { test } from 'node:test'

import { createInstance } from 'i18next'
import { renderToStaticMarkup } from 'react-dom/server'
import { useForm } from 'react-hook-form'
import { I18nextProvider } from 'react-i18next'

import { Form } from '@/components/ui/form'

import { AGENT_HEADER_DEFAULTS } from '../../lib/agent-header-presets'
import {
  CHANNEL_FORM_DEFAULT_VALUES,
  type ChannelFormValues,
} from '../../lib/channel-form'
import { AgentHeaderPresetFields } from '../agent-header-preset-fields'

const i18n = createInstance()
await i18n.init({ lng: 'en', resources: { en: { translation: {} } } })

function PresetForm(props: {
  client?: ChannelFormValues['agent_header_preset']
  headers?: string
  disabled: boolean
}) {
  const form = useForm<ChannelFormValues>({
    defaultValues: {
      ...CHANNEL_FORM_DEFAULT_VALUES,
      agent_header_preset: props.client || '',
      agent_header_defaults: props.headers ?? '{"User-Agent":"custom-version"}',
    },
  })
  return (
    <I18nextProvider i18n={i18n}>
      <Form {...form}>
        <AgentHeaderPresetFields disabled={props.disabled} />
      </Form>
    </I18nextProvider>
  )
}

test('an unconfigured channel offers presets without showing default headers', () => {
  const html = renderToStaticMarkup(<PresetForm disabled={false} />)
  assert.match(html, /Client header preset/)
  assert.doesNotMatch(html, /<textarea/)
})

test('an existing preset displays editable saved headers and respects the permission lock', () => {
  const editable = renderToStaticMarkup(
    <PresetForm client='codex' disabled={false} />
  )
  assert.match(editable, /Default client headers/)
  assert.match(editable, /custom-version/)
  assert.doesNotMatch(editable, /<textarea[^>]*\sdisabled(?:=|\s|>)/)
  const locked = renderToStaticMarkup(<PresetForm client='codex' disabled />)
  assert.match(locked, /<textarea[^>]*\sdisabled(?:=|\s|>)/)
})

test('the built-in Codex preset shows the same version in both headers', () => {
  const headers = AGENT_HEADER_DEFAULTS.codex
  const html = renderToStaticMarkup(
    <PresetForm
      client='codex'
      headers={JSON.stringify(headers)}
      disabled={false}
    />
  )
  assert.ok(html.includes(`User-Agent version: ${headers.version}`))
  assert.match(html, /Versions match/)
})

test('saved header names are case-insensitive and a mismatch is only a warning', () => {
  const headers = JSON.stringify({
    'user-agent': 'codex_cli_rs/1.2.3-beta.1 (custom)',
    Version: '1.2.4',
  })
  const html = renderToStaticMarkup(
    <PresetForm client='codex' headers={headers} disabled={false} />
  )
  assert.ok(html.includes('User-Agent version: 1.2.3-beta.1'))
  assert.match(html, /The version header does not match User-Agent/)
  assert.doesNotMatch(html, /aria-invalid="true"/)
})

test('a single version is shown without comparing missing headers or API dates', () => {
  for (const client of ['codex', 'claude'] as const) {
    const headers =
      client === 'codex'
        ? { 'User-Agent': 'custom/2.3.4' }
        : {
            'User-Agent': 'claude-cli/2.3.4 (external, cli)',
            'anthropic-version': '2023-06-01',
          }
    const html = renderToStaticMarkup(
      <PresetForm client={client} headers={JSON.stringify(headers)} disabled />
    )
    assert.ok(html.includes('User-Agent version: 2.3.4'))
    assert.doesNotMatch(html, /Versions match|does not match/)
  }
})

test('invalid drafts and ambiguous or incomplete headers show no version verdict', () => {
  for (const headers of [
    '{',
    JSON.stringify({ 'User-Agent': 'custom/1.2.', version: '1.2.3' }),
    JSON.stringify({ 'User-Agent': 'custom/1.2.3\nother', version: '1.2.3' }),
    '{"user-agent":"codex_cli_rs/1.2.3","User-Agent":"custom","version":"1.2.3"}',
  ]) {
    const html = renderToStaticMarkup(
      <PresetForm client='codex' headers={headers} disabled={false} />
    )
    assert.doesNotMatch(
      html,
      /User-Agent version:|Versions match|does not match/
    )
  }
})
