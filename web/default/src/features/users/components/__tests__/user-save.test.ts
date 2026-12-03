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
import { test } from 'bun:test'
import assert from 'node:assert/strict'

import { Select } from '@base-ui/react/select'
import { createInstance } from 'i18next'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

import zh from '@/i18n/locales/zh.json'
import type { PermissionCatalog } from '@/lib/admin-permissions'
import { api } from '@/lib/api'

import { createUser, updateUser } from '../../api'
import {
  getUserVerificationOperation,
  transformFormDataToPayload,
} from '../../lib/user-form'

const catalog: PermissionCatalog = {
  resources: [
    {
      resource: 'audit',
      label_key: 'Audit Logs',
      actions: [
        {
          action: 'read',
          label_key: "View other accounts' audit logs",
          description_key: '',
        },
      ],
    },
  ],
  roles: [],
}

test('changing root concurrency omits the unchanged permission matrix and quota', () => {
  const payload = transformFormDataToPayload(
    {
      username: 'fixture',
      display_name: 'fixture',
      role: 100,
      concurrency_limit: 100,
      quota_dollars: 1000,
      admin_permissions: { audit: { read: true } },
    },
    1,
    catalog
  )
  assert.equal(payload.concurrency_limit, 100)
  assert.equal(payload.admin_permissions, undefined)
  assert.equal('quota' in payload, false)
})
test('edited permissions are submitted with verification bound to the managed user', () => {
  const payload = transformFormDataToPayload(
    {
      username: 'fixture',
      display_name: 'fixture',
      role: 10,
      admin_permissions: { audit: { read: false } },
    },
    42,
    catalog,
    true
  )
  assert.deepEqual(payload.admin_permissions, { audit: { read: false } })
  assert.deepEqual(getUserVerificationOperation(payload), {
    scope: 'admin.user.update',
    context: { user_id: 42 },
  })
})

test('empty catalogs and non-admin users cannot rewrite permissions', () => {
  assert.equal(
    transformFormDataToPayload(
      { username: 'fixture', display_name: 'fixture', role: 10 },
      42,
      { resources: [], roles: [] },
      true
    ).admin_permissions,
    undefined
  )
  assert.equal(
    transformFormDataToPayload(
      { username: 'fixture', display_name: 'fixture', role: 1 },
      42,
      catalog,
      true
    ).admin_permissions,
    undefined
  )
})

test('verification is required for password changes and administrator creation only', () => {
  assert.deepEqual(
    getUserVerificationOperation({
      id: 42,
      username: 'fixture',
      display_name: 'fixture',
      password: 'replacement-password',
    }),
    { scope: 'admin.user.update', context: { user_id: 42 } }
  )
  const admin = transformFormDataToPayload(
    {
      username: 'fixture',
      display_name: 'fixture',
      role: 10,
      password: 'initial-password',
    },
    undefined,
    catalog
  )
  assert.deepEqual(getUserVerificationOperation(admin), {
    scope: 'admin.user.create',
    context: { role: 10 },
  })
  assert.deepEqual(admin.admin_permissions, { audit: { read: false } })
  assert.equal(
    getUserVerificationOperation({
      id: 1,
      username: 'fixture',
      display_name: 'fixture',
      concurrency_limit: 100,
    }),
    undefined
  )
  assert.equal(
    getUserVerificationOperation({
      username: 'fixture',
      display_name: 'fixture',
      role: 1,
      password: 'initial-password',
    }),
    undefined
  )
})

test('user save APIs send a proof once and leave routine requests refreshable', async () => {
  const previous = api.defaults.adapter
  const requests: Array<{
    method?: string
    proof: unknown
    skip?: boolean
    path?: string
  }> = []
  api.defaults.adapter = async (config) => {
    requests.push({
      method: config.method,
      proof: config.headers.get('X-Security-Proof'),
      skip: config.skipAuthRefresh,
      path: config.url,
    })
    assert.equal(config.skipBusinessError, true)
    assert.equal(config.skipErrorHandler, true)
    return {
      data: { success: true },
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
    }
  }
  try {
    await updateUser({
      id: 1,
      username: 'fixture',
      display_name: 'fixture',
      concurrency_limit: 100,
    })
    await updateUser(
      {
        id: 42,
        username: 'fixture',
        display_name: 'fixture',
        password: 'replacement-password',
      },
      'fixture-proof'
    )
    await createUser(
      {
        username: 'fixture',
        display_name: 'fixture',
        role: 10,
        password: 'initial-password',
      },
      'create-proof'
    )
    assert.equal(requests[0].proof, undefined)
    assert.notEqual(requests[0].skip, true)
    assert.deepEqual(
      requests.slice(1).map((r) => [r.method, r.proof, r.skip]),
      [
        ['put', 'fixture-proof', true],
        ['post', 'create-proof', true],
      ]
    )
    assert.ok(requests.every((r) => r.path === '/api/user/'))
  } finally {
    api.defaults.adapter = previous
  }
})

test('Chinese concurrency labels and backend permission descriptions resolve', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'zh', resources: { zh } })
  for (const [value, key] of [
    ['custom', 'Custom limit'],
    ['inherit', 'Inherit group limit'],
  ]) {
    const html = renderToStaticMarkup(
      createElement(
        Select.Root,
        { value, items: [{ value, label: i18n.t(key) }] },
        createElement(Select.Trigger, null, createElement(Select.Value))
      )
    )
    assert.ok(html.includes(i18n.t(key)))
    assert.ok(!html.includes(`>${value}<`))
  }
  assert.equal(i18n.t('Audit Logs'), '审计日志')
  assert.equal(
    i18n.t("View other accounts' audit logs"),
    '查看其他账户的审计日志'
  )
  assert.notEqual(
    i18n.t(
      'View audit records from user and admin roles. Root records are always excluded.'
    ),
    'View audit records from user and admin roles. Root records are always excluded.'
  )
  assert.equal(
    i18n.t('Security verification has expired. Please verify again.'),
    '安全验证已过期，请重新验证。'
  )
})
