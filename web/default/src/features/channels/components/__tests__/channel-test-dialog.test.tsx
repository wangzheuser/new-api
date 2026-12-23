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

import {
  ChannelTestName,
  FailureResultContent,
} from '../dialogs/channel-test-dialog'

test('channel test name keeps descenders visible and exposes the full truncated name', () => {
  const html = renderToStaticMarkup(<ChannelTestName name='xingchi-gpt' />)
  assert.match(html, /title="xingchi-gpt"/)
  assert.match(html, /leading-normal/)
  assert.match(html, /truncate/)
  assert.match(html, />xingchi-gpt</)
})

test('a failed connection displays the provider status and treats its message as plain text', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: { en: { translation: {} } } })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={i18n}>
      <FailureResultContent
        result={{
          status: 'error',
          httpStatus: 403,
          error: 'Denied <demo@example.test>',
        }}
      />
    </I18nextProvider>
  )
  assert.match(html, /HTTP 403/)
  assert.match(html, /Denied &lt;demo@example.test&gt;/)
})
