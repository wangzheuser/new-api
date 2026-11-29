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
import { expect, test } from 'bun:test'

import * as classic from '../classic/src/components/playground/configStorage'
import * as modern from '../default/src/features/playground/lib/storage/storage'

test('both themes bind delayed saves and clears to their original account', () => {
  const values = new Map<string, string>()
  const original = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: (key: string) => values.get(key) ?? null,
      setItem: (key: string, value: string) => values.set(key, value),
      removeItem: (key: string) => values.delete(key),
    },
  })
  try {
    values.set('playground_messages', 'unowned')
    classic.saveConfig({ model: 'anonymous' }, 0)
    expect(classic.loadConfig(0).inputs).toBeDefined()
    expect(values.size).toBe(1)
    modern.saveConfig({ model: 'a' }, 1)
    modern.saveConfig({ model: 'b' }, 2)
    modern.saveConfig({ model: 'late-a' }, 1)
    expect(modern.loadConfig(2).model).toBe('b')
    expect(modern.loadConfig(1).model).toBe('late-a')
    modern.clearPlaygroundData(2)
    expect(modern.loadConfig(2)).toEqual({})
    expect(modern.loadConfig(1).model).toBe('late-a')

    classic.saveMessages([{ content: 'a' }], 1)
    classic.saveMessages([{ content: 'b' }], 2)
    classic.saveMessages([{ content: 'late-a' }], 1)
    expect(classic.loadMessages(2)).toEqual([{ content: 'b' }])
    classic.clearConfig(1)
    expect(modern.loadConfig(1).model).toBe('late-a')
    classic.saveMessages([{ content: 'new-a' }], 1)
    classic.clearConfig(2)
    expect(classic.loadMessages(2)).toBeNull()
    expect(classic.loadMessages(1)).toEqual([{ content: 'new-a' }])
    expect(values.get('playground_messages')).toBe('unowned')
  } finally {
    if (original) Object.defineProperty(globalThis, 'localStorage', original)
    else Reflect.deleteProperty(globalThis, 'localStorage')
  }
})
