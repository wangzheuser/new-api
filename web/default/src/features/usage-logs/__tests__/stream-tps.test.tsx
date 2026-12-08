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

test('streaming speed below 500 shows only the larger rounded value', () => {
  const html = renderSpeed(stream)
  assert.match(html, />42 t\/s</)
  assert.equal((html.match(/t\/s/g) ?? []).length, 1)
  assert.doesNotMatch(html, /End-to-end avg|After first SSE event/)
})

test('non-streaming speed uses only the full duration even with FRT', () => {
  const html = renderSpeed({ ...stream, isStream: false })
  assert.match(html, />8 t\/s</)
  assert.equal((html.match(/t\/s/g) ?? []).length, 1)
})

test('burst speed above 500 falls back to the smaller end-to-end value', () => {
  const html = renderSpeed({
    isStream: true,
    useTimeSec: 53,
    useTimeMs: 53187,
    completionTokens: 481,
    frtMs: 53091,
  })
  assert.match(html, />9 t\/s</)
  assert.doesNotMatch(html, /5010|End-to-end avg|After first SSE event/)
})

test('rounded 500 threshold switches to the smaller value without capping it', () => {
  for (const entry of [
    { output: 499, frt: 9000, expected: 499 },
    { output: 500, frt: 9000, expected: 50 },
    { output: 1249, frt: 7500, expected: 125 },
    { output: 6000, frt: 5000, expected: 600 },
  ]) {
    const html = renderSpeed({
      isStream: true,
      useTimeSec: 10,
      useTimeMs: 10000,
      completionTokens: entry.output,
      frtMs: entry.frt,
    })
    assert.ok(html.includes(`>${entry.expected} t/s<`))
  }
})

test('invalid FRT falls back to average rather than a fabricated zero speed', () => {
  for (const frtMs of [
    undefined,
    -1000,
    0,
    32000,
    33000,
    Number.NaN,
    Number.POSITIVE_INFINITY,
  ]) {
    assert.match(renderSpeed({ ...stream, frtMs }), />8 t\/s</)
  }
})

test('invalid total duration or output shows no numeric speed', () => {
  for (const props of [
    { ...stream, completionTokens: 0 },
    { ...stream, completionTokens: -1 },
    { ...stream, completionTokens: Number.NaN },
    { ...stream, completionTokens: Number.POSITIVE_INFINITY },
    { ...stream, useTimeSec: 0 },
    { ...stream, useTimeSec: -1 },
    { ...stream, useTimeSec: Number.NaN },
    { ...stream, useTimeSec: Number.POSITIVE_INFINITY },
  ]) {
    const html = renderSpeed(props)
    assert.match(html, />—</)
    assert.doesNotMatch(html, /t\/s/)
  }
})

test('millisecond timing preserves first-token labels and legacy fallback', () => {
  const precise = {
    ...stream,
    useTimeSec: 15,
    useTimeMs: 15800,
    frtMs: 15350,
    completionTokens: 152,
  }
  assert.match(renderSpeed(precise), />338 t\/s</)
  assert.match(renderSpeed({ ...precise, isStream: false }), />10 t\/s</)
  assert.match(renderSpeed({ ...precise, useTimeMs: undefined }), />10 t\/s</)
  for (const indicator of ['bar', 'dot'] as const) {
    const timing = renderToStaticMarkup(
      <I18nextProvider i18n={i18n}>
        <TimingMetricsCell {...precise} indicator={indicator} />
      </I18nextProvider>
    )
    assert.match(timing, /First token/)
    assert.match(timing, /Duration/)
    assert.match(timing, />15\.3s</)
    assert.match(timing, />15\.8s</)
    assert.doesNotMatch(timing, /First SSE event/)
  }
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
})
