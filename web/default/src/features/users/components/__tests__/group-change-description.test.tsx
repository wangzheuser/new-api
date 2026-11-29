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
import { createInstance } from 'i18next'
import { renderToStaticMarkup } from 'react-dom/server'
import { useForm } from 'react-hook-form'
import { I18nextProvider } from 'react-i18next'
import { Form, FormField, FormItem } from '@/components/ui/form'
import { UserGroupChangeDescription } from '../users-mutate-drawer'

function GroupDescriptionFixture(props: { groupOnEnd: string }) {
  const form = useForm({ defaultValues: { group: 'VIP' } })
  return (
    <Form {...form}>
      <FormField
        control={form.control}
        name='group'
        render={({ field }) => (
          <FormItem>
            <UserGroupChangeDescription
              user={{ group: '国模', group_on_end: props.groupOnEnd }}
              selectedGroup={field.value}
            />
          </FormItem>
        )}
      />
    </Form>
  )
}

test('editing the current group keeps the subscription expiry target visible', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={i18n}>
      <GroupDescriptionFixture groupOnEnd='default' />
    </I18nextProvider>
  )
  assert.match(html, /Subscription activation and expiry can change this group later/)
  assert.match(html, /Group on subscription expiry.*default/)
})

test('editing a user without group transitions shows the immediate effect', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const html = renderToStaticMarkup(
    <I18nextProvider i18n={i18n}>
      <GroupDescriptionFixture groupOnEnd='' />
    </I18nextProvider>
  )
  assert.match(html, /Requests following the user group use this group immediately/)
  assert.doesNotMatch(html, /Group on subscription expiry/)
})
