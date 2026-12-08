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
import type { ComponentProps } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { I18nextProvider } from 'react-i18next'

import { getLogDurationSeconds } from '../../../../../shared/usage-log-timing'
import {
  StreamTpsCell,
  TimingMetricsCell,
} from '../components/timing-metrics-cell'

const i18n = createInstance()
await i18n.init({ lng: 'en', resources: {} })

const stream = {
  isStream: true,
  useTimeSec: 32,
  completionTokens: 265,
  frtMs: 25631,
}

/** Render the speed shared by desktop and mobile logs. */
function renderSpeed(props: ComponentProps<typeof StreamTpsCell>): string {
  return renderToStaticMarkup(
    <I18nextProvider i18n={i18n}>
      <StreamTpsCell {...props} />
    </I18nextProvider>
  )
}

test('streaming speed separates end-to-end average from post-first estimate', () => {
  const html = renderSpeed(stream)
  assert.match(html, /End-to-end avg: 8 t\/s/)
  assert.match(html, /After first SSE event \(est\.\): 42 t\/s/)
})

test('non-streaming speed uses the full duration average only', () => {
  const html = renderSpeed({ ...stream, isStream: false })
  assert.match(html, /End-to-end avg: 8 t\/s/)
  assert.doesNotMatch(html, /After first SSE event/)
})

test('481-token response reports its end-to-end average separately from its burst estimate', () => {
  const html = renderSpeed({
    isStream: true,
    useTimeSec: 53,
    useTimeMs: 53187,
    completionTokens: 481,
    frtMs: 53091,
  })
  assert.match(html, /End-to-end avg: 9 t\/s/)
  assert.match(html, /After first SSE event \(est\.\): 5010 t\/s/)
})

test('post-first estimate is unavailable without valid timing or output', () => {
  for (const props of [
    { ...stream, frtMs: undefined },
    { ...stream, frtMs: -1000 },
    { ...stream, frtMs: 32000 },
    { ...stream, frtMs: 33000 },
    { ...stream, completionTokens: 0 },
  ]) {
    assert.match(renderSpeed(props), /After first SSE event \(est\.\): —/)
  }
})

test('millisecond duration fixes averages while preserving legacy-second fallback', () => {
  const precise = {
    ...stream,
    useTimeSec: 15,
    useTimeMs: 15800,
    frtMs: 15350,
    completionTokens: 152,
  }
  const html = renderSpeed(precise)
  assert.match(html, /End-to-end avg: 10 t\/s/)
  assert.match(html, /After first SSE event \(est\.\): 338 t\/s/)
  assert.match(
    renderSpeed({ ...precise, isStream: false }),
    /End-to-end avg: 10 t\/s/
  )
  const timing = renderToStaticMarkup(
    <I18nextProvider i18n={i18n}>
      <TimingMetricsCell {...precise} />
    </I18nextProvider>
  )
  assert.match(timing, /First SSE event/)
  assert.match(timing, />15\.8s</)
  assert.equal(getLogDurationSeconds(15, 15800), 15.8)
  assert.equal(getLogDurationSeconds(15, 0), 0)
  for (const invalid of [
    undefined,
    null,
    -1,
    Number.NaN,
    Number.POSITIVE_INFINITY,
    '15800',
  ]) {
    assert.equal(getLogDurationSeconds(15, invalid), 15)
  }
  assert.match(
    renderSpeed({ ...precise, useTimeMs: undefined }),
    /End-to-end avg: 10 t\/s/
  )
  assert.match(
    renderSpeed({ ...precise, useTimeMs: undefined }),
    /After first SSE event \(est\.\): —/
  )
})
