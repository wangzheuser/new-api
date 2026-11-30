/*
Copyright (C) 2025 QuantumNous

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

import React, { useEffect, useState } from 'react';
import {
  Button,
  Input,
  InputNumber,
  Select,
  Space,
  Table,
  Typography,
} from '@douyinfe/semi-ui';
import { useTranslation } from 'react-i18next';
import { API, showError, showSuccess } from '../../helpers';

export default function ConcurrencyLimitSetting(props) {
  const { t } = useTranslation();
  const [limits, setLimits] = useState({});
  const [groups, setGroups] = useState([]);
  const [group, setGroup] = useState('');
  const [limit, setLimit] = useState(4);
  const [search, setSearch] = useState('');
  const [saving, setSaving] = useState(false);
  const [invalid, setInvalid] = useState(false);
  useEffect(() => {
    try {
      const parsed = JSON.parse(props.value || '{}');
      if (!parsed || Array.isArray(parsed) || typeof parsed !== 'object')
        throw new Error();
      setLimits(parsed);
      setInvalid(false);
    } catch {
      setInvalid(true);
      showError(t('Invalid JSON format or values out of allowed range'));
    }
  }, [props.value, t]);
  useEffect(() => {
    API.get('/api/group/')
      .then((res) => {
        if (!res.data.success) throw new Error(res.data.message);
        setGroups(res.data.data);
      })
      .catch(() => showError(t('Failed to load groups')));
  }, [t]);
  const valid = (value) =>
    Number.isInteger(value) && value >= 1 && value <= 2147483647;
  const save = async () => {
    setSaving(true);
    try {
      const res = await API.put('/api/option/', {
        key: 'GroupConcurrencyLimits',
        value: JSON.stringify(limits),
      });
      if (!res.data.success) throw new Error(res.data.message);
      showSuccess(t('保存成功'));
      props.refresh();
    } catch (error) {
      showError(error.message || t('保存失败，请重试'));
    } finally {
      setSaving(false);
    }
  };
  return (
    <section className='space-y-4 mb-8' aria-label={t('Per-user concurrency')}>
      <Typography.Title heading={5}>
        {t('Per-user concurrency')}
      </Typography.Title>
      <p>{t('Default per user: 4. Personal overrides take priority.')}</p>
      <p>{t('All API keys and request groups of a user share this limit.')}</p>
      <Space wrap>
        <Select
          aria-label={t('Account group')}
          placeholder={t('Select group')}
          value={group}
          filter
          optionList={groups
            .filter((name) => !Object.hasOwn(limits, name))
            .map((name) => ({ label: name, value: name }))}
          onChange={setGroup}
          style={{ minWidth: 180 }}
        />
        <InputNumber
          aria-label={t('Per-user concurrency')}
          min={1}
          max={2147483647}
          precision={0}
          value={limit}
          onChange={setLimit}
        />
        <Button
          disabled={
            invalid || !group || !valid(limit) || Object.hasOwn(limits, group)
          }
          onClick={() => {
            setLimits((previous) => ({ ...previous, [group]: limit }));
            setGroup('');
          }}
        >
          {t('Add group')}
        </Button>
      </Space>
      <Input
        aria-label={t('Search group names...')}
        placeholder={t('Search group names...')}
        value={search}
        onChange={setSearch}
      />
      <Table
        pagination={false}
        rowKey='group'
        empty={t('All account groups use the default limit of 4.')}
        dataSource={Object.entries(limits)
          .filter(([name]) => name.toLowerCase().includes(search.toLowerCase()))
          .map(([name, value]) => ({ group: name, limit: value }))}
        columns={[
          { title: t('Account group'), dataIndex: 'group' },
          {
            title: t('Per-user concurrency'),
            render: (_, row) => (
              <InputNumber
                aria-label={row.group + ' ' + t('Per-user concurrency')}
                min={1}
                max={2147483647}
                precision={0}
                value={row.limit}
                onChange={(value) =>
                  setLimits((previous) => ({ ...previous, [row.group]: value }))
                }
              />
            ),
          },
          {
            title: t('Actions'),
            render: (_, row) => (
              <Button
                type='tertiary'
                onClick={() =>
                  setLimits((previous) => {
                    const next = { ...previous };
                    delete next[row.group];
                    return next;
                  })
                }
              >
                {t('Restore default')}
              </Button>
            ),
          },
        ]}
      />
      <Button
        loading={saving}
        disabled={
          invalid ||
          Object.values(limits).some((value) => !valid(value)) ||
          JSON.stringify(limits) === (props.value || '{}')
        }
        onClick={save}
      >
        {t('Save concurrency limits')}
      </Button>
    </section>
  );
}
