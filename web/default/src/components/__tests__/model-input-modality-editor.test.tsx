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
import { I18nextProvider } from 'react-i18next'

import { ModelInputModalityEditor } from '../model-input-modality-editor'

test('channel document selection shows the effective default and stays disabled until overridden', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: { en: { translation: {} } } })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={i18n}>
      <ModelInputModalityEditor
        scope='channel'
        modelOptions={['inherited', 'explicit']}
        globalValue={{ inherited: ['text', 'no_document'] }}
        value={{ explicit: ['text', 'document'] }}
        onChange={() => {}}
      />
    </I18nextProvider>
  )
  const selects = html.match(/<select\b[^>]*>[\s\S]*?<\/select>/g) ?? []
  const inherited = selects.find((s) =>
    s.includes('aria-label="Document input for inherited"')
  )
  const explicit = selects.find((s) =>
    s.includes('aria-label="Document input for explicit"')
  )
  assert.ok(inherited && explicit)
  assert.match(inherited, /<select[^>]* disabled=/)
  assert.match(
    inherited,
    /<option[^>]*selected[^>]*>Inherit global settings \(Disabled\)/
  )
  assert.doesNotMatch(explicit, /<select[^>]* disabled=/)
  assert.match(explicit, /<option[^>]*selected[^>]*>Enabled</)
})
