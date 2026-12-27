import { useRef, useState } from 'react'

import { msg } from '@/i18n'
import { newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { fileStores, problem, type SaveStore, type Store } from './api'
import { useOperation } from './useOperation'
import L from './messages.json'
import { Form, FormDrawer, Hint, Input, PasswordInput, Select } from '@/kit'

const ST = msg.admin.env.storage
const C = msg.admin.common
const bytes = (value: string) => new TextEncoder().encode(value).length

export interface Fields {
  envId: string
  name: string
  endpoint: string
  bucket: string
  region?: string
  accessKey?: string
  secretKey?: string
}

export function validEndpoint(value: string) {
  if (!/^https?:\/\/[^/?#\s]+/i.test(value) || /[?#\\\s]/.test(value)) return false
  try {
    const url = new URL(value)
    return !!url.hostname && !url.username && !url.password
  } catch {
    return false
  }
}

export function buildStore(values: Fields, old?: Store): SaveStore {
  const accessKey = values.accessKey?.trim() ?? ''
  const secretKey = values.secretKey?.trim() ?? ''
  const endpoint = values.endpoint.trim()
  if (!old?.hasCredentials || old.config.endpoint !== endpoint || accessKey || secretKey) {
    if (![accessKey, secretKey].every((v) => v && bytes(v) <= 512 && !/[\r\n\0]/.test(v))) {
      throw new Error(L.credentialError)
    }
  }
  return {
    envId: old?.envId ?? values.envId,
    name: values.name.trim(),
    config: {
      endpoint,
      bucket: values.bucket.trim(),
      region: values.region?.trim() ?? '',
      signatureVersion: 'v4',
    },
    ...(accessKey && secretKey ? { credentials: { accessKey, secretKey } } : {}),
  }
}

const rules = (ok: (value: string) => boolean, message: string) => [
  {
    validator: (_: unknown, raw?: string) =>
      ok(raw?.trim() ?? '') ? Promise.resolve() : Promise.reject(new Error(message)),
  },
]
const nameRules = rules((v) => !!v && [...v].length <= 128 && !/\p{Cc}/u.test(v), L.nameError)
const bucketRules = rules(
  (v) => !!v && bytes(v) <= 128 && !/[/\\\r\n\0 ]/.test(v) && v !== '.' && v !== '..',
  L.bucketError,
)
const regionRules = rules((v) => /^[a-zA-Z0-9-]{0,64}$/.test(v), L.regionError)

interface Props {
  row?: Store
  view: boolean
  stale: boolean
  options: { value: string; label: string }[]
  close: () => void
  saved: (row: Store) => void
  reload: (issue: string) => void
}

export function StoreEditor({ row, view, stale, options, close, saved, reload }: Props) {
  const [form] = Form.useForm<Fields>()
  const endpoint = Form.useWatch('endpoint', form)
  const [dirty, setDirty] = useState(false)
  const [error, setError] = useState('')
  const key = useRef('')
  const environment = useRef(row?.envId)
  const { run, busy } = useOperation()
  const required = !row?.hasCredentials || endpoint?.trim() !== row.config.endpoint
  const readonly = view || stale

  function reject(error: unknown) {
    const issue = problem(error, L.unknown)
    if (issue !== L.unknown) {
      key.current = ''
      form.setFieldsValue({ accessKey: '', secretKey: '' })
    }
    if (issue === L.denied || issue === L.missing || issue === L.conflict) reload(issue)
    const fields = isApiError(error) ? error.fieldErrors.map((f) => f.field) : []
    if (issue === L.invalid && fields.includes('name')) {
      form.setFields([{ name: 'name', errors: [L.nameError] }])
    }
    setError(
      issue === L.invalid && fields.includes('credentials')
        ? L.credentialError
        : issue === L.invalid && fields.includes('config')
          ? L.configError
          : issue,
    )
  }

  function submit(values: Fields) {
    if (readonly || busy || (!row && !options.some((opt) => opt.value === values.envId))) return
    let body: SaveStore
    try {
      body = buildStore(values, row)
    } catch {
      form.setFields([
        { name: 'accessKey', errors: [L.credentialError] },
        { name: 'secretKey', errors: [L.credentialError] },
      ])
      form.scrollToField(values.accessKey ? 'secretKey' : 'accessKey', { focus: true })
      return
    }
    key.current ||= newIdempotencyKey()
    setError('')
    void run((signal) => fileStores.save(row, body, key.current, signal), saved, reject)
  }

  return (
    <FormDrawer
      open
      title={view ? L.detail : row ? L.edit : L.add}
      size={480}
      readOnly={readonly}
      dirty={!readonly && dirty}
      submitting={busy}
      submitText={C.save}
      error={stale ? L.stale : error}
      onClose={() => {
        if (!busy) close()
      }}
      onSubmit={() => form.submit()}
    >
      <Form
        name="fileStoreRegistration"
        form={form}
        disabled={readonly || busy}
        onFinish={submit}
        scrollToFirstError={{ focus: true }}
        initialValues={
          row
            ? {
                envId: row.envId,
                name: row.name,
                endpoint: row.config.endpoint,
                bucket: row.config.bucket,
                region: row.config.region,
              }
            : undefined
        }
        onValuesChange={(changes) => {
          setError('')
          setDirty(true)
          key.current = ''
          if ('envId' in changes) {
            if (environment.current) form.resetFields(['name', 'endpoint', 'bucket', 'region'])
            environment.current = changes.envId
          }
          if ('envId' in changes || 'endpoint' in changes)
            form.setFieldsValue({ accessKey: '', secretKey: '' })
        }}
      >
        <Form.Item name="envId" label={L.env} rules={[{ required: true, message: L.envHint }]}>
          <Select options={options} placeholder={L.envHint} disabled={!!row || busy} />
        </Form.Item>
        <Form.Item name="name" label={L.name} required rules={nameRules}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="endpoint"
          label={ST.endpoint}
          required
          rules={rules(validEndpoint, L.endpointError)}
        >
          <Input placeholder={ST.endpointPlaceholder} autoComplete="off" />
        </Form.Item>
        <Form.Item name="bucket" label={ST.bucket} required rules={bucketRules}>
          <Input placeholder={ST.bucketPlaceholder} />
        </Form.Item>
        <Form.Item name="region" label={ST.region} rules={regionRules}>
          <Input placeholder={ST.regionPlaceholder} />
        </Form.Item>
        {readonly ? (
          <Form.Item label={L.credentials}>
            {row?.hasCredentials ? C.configured : C.unconfigured}
          </Form.Item>
        ) : (
          <>
            <Form.Item
              name="accessKey"
              label={ST.accessKey}
              required={required}
              extra={required ? L.renew : L.keep}
            >
              <PasswordInput toggle={false} autoComplete="new-password" />
            </Form.Item>
            <Form.Item name="secretKey" label={ST.secretKey} required={required}>
              <PasswordInput toggle={false} autoComplete="new-password" />
            </Form.Item>
          </>
        )}
        <Hint>{L.signature}</Hint>
      </Form>
    </FormDrawer>
  )
}
