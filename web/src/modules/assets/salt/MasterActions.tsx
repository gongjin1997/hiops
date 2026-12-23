import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { Form, FormDrawer, Input, Notice, PasswordInput } from '@/kit'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { assetKeys, type SaltMaster } from '../api'
import { isValidIpAddress } from '../util'
import { reason, type Access } from './access'
import M from './messages.json'

const fields = msg.assets.nodes.salt.masters
type Edit = Pick<SaltMaster, 'endpoint' | 'address' | 'username'> & { password?: string }
export type MasterAction = { item: SaltMaster; mode: 'edit' | 'scan' }

export function MasterActions({
  access,
  action,
  close,
}: {
  access: Access
  action: MasterAction
  close: () => void
}) {
  const { env, current } = access
  const client = useQueryClient()
  const { item, mode } = action
  const edit = mode === 'edit'
  const [form] = Form.useForm<Edit>()
  const [pending, loading] = useState(false)
  const [result, message] = useState<string>()
  const [error, fail] = useState<string>()
  const active = useRef<AbortController | null>(null)
  useLayoutEffect(
    () => () => {
      active.current?.abort()
    },
    [],
  )
  const changed = (values: Edit) =>
    item.endpoint !== values.endpoint?.trim() ||
    item.address !== values.address?.trim() ||
    item.username !== values.username?.trim()
  async function run(values?: Edit) {
    if (!current() || active.current || edit !== !!values) return
    const controller = new AbortController()
    active.current = controller
    const valid = () => current() && !controller.signal.aborted
    const path = envApi(env, '/salt/masters/' + item.id)
    const opts = { signal: controller.signal, expectedStatus: 200 }
    loading(true)
    fail(undefined)
    message(undefined)
    try {
      if (!Number.isSafeInteger(item.revision) || item.revision < 1) {
        fail(M.expiredMaster)
        return
      }
      if (values) {
        const saved = await api.put<SaltMaster>(
          path,
          {
            revision: item.revision,
            endpoint: values.endpoint.trim(),
            address: values.address.trim(),
            username: values.username.trim(),
            ...(values.password ? { password: values.password } : {}),
          },
          opts,
        )
        if (!valid()) return
        if (saved?.id !== item.id || saved.revision !== item.revision + 1) {
          fail(M.invalid)
          return
        }
        form.resetFields()
        message(M.saved)
        for (const key of [
          assetKeys.saltBindings(env),
          assetKeys.saltFiles(env),
          assetKeys.hosts(env),
        ])
          void client.invalidateQueries({ queryKey: key })
      } else {
        const response = await api.post<SaltMaster>(
          path + '/scan',
          { revision: item.revision },
          opts,
        )
        if (!valid()) return
        if (
          response?.id !== item.id ||
          response.revision !== item.revision ||
          response.running !== response.status ||
          !['ok', 'fail'].includes(response.status)
        ) {
          fail(M.invalid)
          return
        }
        if (response.status === 'ok') message(M.scanOk)
        else fail(M.scanFail)
      }
      void client.invalidateQueries({ queryKey: assetKeys.saltMasters(env) })
    } catch (e) {
      if (!valid()) return
      if (values) form.setFieldValue('password', '')
      fail(isApiError(e) && e.status === 409 ? M.expiredMaster : reason(e))
    } finally {
      if (valid()) loading(false)
      active.current = null
    }
  }

  return (
    <FormDrawer
      open
      size={480}
      title={edit ? M.editTitle : M.scanTitle}
      onClose={() => {
        if (!active.current) close()
      }}
      submitting={pending}
      readOnly={!!result}
      onSubmit={() => (edit ? form.submit() : void run())}
      submitText={edit ? msg.common.save : M.scan}
      error={error}
    >
      {result ? (
        <Notice type="success">{result}</Notice>
      ) : edit ? (
        <Form
          form={form}
          onFinish={run}
          disabled={pending}
          initialValues={{
            endpoint: item.endpoint,
            address: item.address,
            username: item.username,
          }}
        >
          <Notice type="warning">{M.editHint}</Notice>
          <Form.Item
            name="endpoint"
            label={fields.endpoint}
            rules={[{ required: true, whitespace: true }]}
          >
            <Input />
          </Form.Item>
          <Form.Item
            name="address"
            label={fields.address}
            rules={[
              {
                required: true,
                validator: (_, v) =>
                  isValidIpAddress(v ?? '')
                    ? Promise.resolve()
                    : Promise.reject(new Error(msg.assets.hosts.form.invalidIp)),
              },
            ]}
          >
            <Input />
          </Form.Item>
          <Form.Item
            name="username"
            label={fields.username}
            rules={[{ required: true, whitespace: true, min: 3 }]}
          >
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name="password"
            label={fields.password}
            extra={M.password}
            dependencies={['endpoint', 'address', 'username']}
            rules={[
              {
                validator: (_, v) =>
                  !v && changed(form.getFieldsValue())
                    ? Promise.reject(new Error(M.password))
                    : Promise.resolve(),
              },
            ]}
          >
            <PasswordInput autoComplete="new-password" />
          </Form.Item>
        </Form>
      ) : (
        <strong>
          {item.endpoint} · {item.address}
        </strong>
      )}
    </FormDrawer>
  )
}
