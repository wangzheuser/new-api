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
import { afterEach, beforeEach, describe, test } from 'node:test'

import {
  readChannelTestPrompt,
  readChannelTestStream,
  readChannelTestStreamForEndpoint,
  writeChannelTestPrompt,
  writeChannelTestStream,
} from '../channel-test-prompt'

let originalWindow: PropertyDescriptor | undefined
let storage: Map<string, string>

beforeEach(() => {
  originalWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
  storage = new Map()
  const localStorage: Storage = {
    get length() {
      return storage.size
    },
    clear: () => storage.clear(),
    getItem: (key) => storage.get(key) ?? null,
    key: (index) => [...storage.keys()][index] ?? null,
    removeItem: (key) => storage.delete(key),
    setItem: (key, value) => storage.set(key, value),
  }
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: { localStorage },
  })
})

afterEach(() => {
  if (originalWindow) {
    Object.defineProperty(globalThis, 'window', originalWindow)
  } else {
    Reflect.deleteProperty(globalThis, 'window')
  }
})

describe('channel test stream preference', () => {
  test('defaults to non-streaming and restores a saved preference per channel', () => {
    assert.equal(readChannelTestStream(101), false)

    writeChannelTestStream(101, true)

    assert.equal(readChannelTestStream(101), true)
    assert.equal(readChannelTestStream(102), false)

    writeChannelTestStream(101, false)

    assert.equal(readChannelTestStream(101), false)
  })

  test('enables a channel quick test from its saved preference', () => {
    writeChannelTestStream(101, true)

    assert.equal(readChannelTestStreamForEndpoint(101, 'auto'), true)
    assert.equal(readChannelTestStreamForEndpoint(102, 'auto'), false)
  })

  test('preserves the saved preference while a non-streaming endpoint disables streaming', () => {
    writeChannelTestStream(101, true)

    assert.equal(
      readChannelTestStreamForEndpoint(101, 'openai-response-compact'),
      false
    )
    assert.equal(readChannelTestStream(101), true)
    assert.equal(readChannelTestStreamForEndpoint(101, 'openai'), true)
  })

  test('falls back to default prompt and non-streaming without browser storage', () => {
    Object.defineProperty(window, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('Storage is unavailable')
      },
    })

    assert.equal(readChannelTestPrompt(101), 'hi')
    assert.equal(readChannelTestStream(101), false)
    assert.equal(readChannelTestStreamForEndpoint(101, 'auto'), false)
    assert.doesNotThrow(() => writeChannelTestStream(101, true))
    assert.doesNotThrow(() => writeChannelTestPrompt(101, 'test'))
  })
})
