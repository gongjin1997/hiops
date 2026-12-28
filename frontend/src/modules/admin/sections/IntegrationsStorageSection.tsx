// 集成配置 · 对象存储与镜像仓库分区（页面设计「集成配置」、R1）。
import { useEffect, useState } from 'react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { adminApi, adminKeys, usePlatformIntegrations, type IntegrationTestResult } from '../api'
import { ObjectStores } from '../fileStores/ObjectStores'
import s from '../admin.module.css'
import {
  Button,
  Disclosure,
  Form,
  FormActions,
  Input,
  Notice,
  PasswordInput,
  SectionTitle,
  Select,
  SettingsForm,
  Status,
  Switch,
  Textarea,
} from '@/kit'

const I = msg.admin.integrations
const ST = msg.admin.env.storage
const R = msg.admin.env.registry
const C = msg.admin.common

/** 启用后才必填：关着的连接什么都可以不填，打开后连接地址、桶名这些缺一个都连不上。 */
const requiredWhen = (on: boolean, label: string) => [
  { required: on, message: msg.common.fieldRequired(label) },
]

interface StorageFormVals {
  enabled: boolean
  endpoint: string
  bucket: string
  region: string
  signatureVersion: string
  accessKey: string
  secretKey: string
}

export function IntegrationsStorageSection() {
  return (
    <div className={s.section}>
      <ObjectStores />
      <div className="mx-0 my-2 h-px bg-border" />
      <DefaultObjectStore />
    </div>
  )
}

function DefaultObjectStore() {
  const list = usePlatformIntegrations()
  const item = list.data?.items.find((x) => x.kind === 'object_store')
  const perms = usePermissions(undefined)
  const canWrite = perms.has('system.integration:write')
  const [form] = Form.useForm<StorageFormVals>()
  const enabled = !!Form.useWatch('enabled', form)
  const [testRes, setTestRes] = useState<IntegrationTestResult | null>(null)

  useEffect(() => {
    if (!item) return
    const cfg = item.config ?? {}
    form.setFieldsValue({
      enabled: item.enabled,
      endpoint: String(cfg.endpoint ?? ''),
      bucket: String(cfg.bucket ?? ''),
      region: String(cfg.region ?? ''),
      signatureVersion: String(cfg.signatureVersion || 'v4'),
      accessKey: '',
      secretKey: '',
    })
  }, [item, form])

  const save = useAction(
    (vals: StorageFormVals) => {
      const config = {
        endpoint: vals.endpoint.trim(),
        bucket: vals.bucket.trim(),
        region: vals.region.trim(),
        signatureVersion: vals.signatureVersion || 'v4',
      }
      const credentials =
        vals.accessKey.trim() || vals.secretKey.trim()
          ? { accessKey: vals.accessKey.trim(), secretKey: vals.secretKey.trim() }
          : undefined
      return adminApi.savePlatformIntegration('object_store', {
        enabled: vals.enabled,
        config,
        credentials,
      })
    },
    {
      invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
      success: ST.saved,
      form,
      fieldMap: {
        'config.endpoint': 'endpoint',
        'config.bucket': 'bucket',
        'config.region': 'region',
        'config.signatureVersion': 'signatureVersion',
        credentials: 'accessKey',
      },
      errorToast: false,
      onSuccess: () => setTestRes(null),
    },
  )

  const test = useAction(() => adminApi.testPlatformIntegration('object_store'), {
    invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
    errorToast: false,
    onSuccess: (res) => setTestRes(res),
  })

  return (
    <div className="flex flex-col gap-4">
      <SectionTitle
        topic="storage"
        extra={item && <Status domain="integration" value={item.status} />}
      >
        {I.storage.defaultTitle}
      </SectionTitle>
      <span className="text-13 text-muted-foreground">{I.storage.defaultDesc}</span>
      {testRes && (
        <Notice type={testRes.ok ? 'success' : 'error'}>
          {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
        </Notice>
      )}
      {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
      <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="endpoint" label={ST.endpoint} rules={requiredWhen(enabled, ST.endpoint)}>
          <Input placeholder={ST.endpointPlaceholder} />
        </Form.Item>
        <Form.Item name="bucket" label={ST.bucket} rules={requiredWhen(enabled, ST.bucket)}>
          <Input placeholder={ST.bucketPlaceholder} />
        </Form.Item>
        <Form.Item name="region" label={ST.region}>
          <Input placeholder={ST.regionPlaceholder} />
        </Form.Item>
        <Form.Item
          name="accessKey"
          label={ST.accessKey}
          extra={item?.hasCredentials ? C.secretHint : undefined}
          rules={requiredWhen(enabled && !item?.hasCredentials, ST.accessKey)}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="secretKey"
          label={ST.secretKey}
          extra={item?.hasCredentials ? C.secretHint : undefined}
          rules={requiredWhen(enabled && !item?.hasCredentials, ST.secretKey)}
        >
          <PasswordInput autoComplete="new-password" />
        </Form.Item>
        <Disclosure label={C.advanced}>
          <Form.Item name="signatureVersion" label={ST.signatureVersion} extra={ST.sigHint}>
            <Select
              options={[
                { value: 'v4', label: ST.sigV4 },
                { value: 'v2', label: ST.sigV2 },
              ]}
            />
          </Form.Item>
        </Disclosure>
        {canWrite && (
          <FormActions>
            {item?.configured && (
              <Button variant="outline" loading={test.isPending} onClick={() => test.mutate()}>
                {C.test}
              </Button>
            )}
            <Button type="submit" loading={save.isPending}>
              {C.save}
            </Button>
          </FormActions>
        )}
      </SettingsForm>
    </div>
  )
}

interface RegistryFormVals {
  enabled: boolean
  url: string
  namespace: string
  tokenRealm: string
  mode: string
  username?: string
  password?: string
  token?: string
  caCertPem?: string
  allowInsecureHttp?: boolean
}

export function IntegrationsRegistrySection() {
  const perms = usePermissions(undefined)
  const canWrite = perms.has('system.integration:write')
  const list = usePlatformIntegrations()
  const item = list.data?.items.find((x) => x.kind === 'oci_registry')
  const [form] = Form.useForm<RegistryFormVals>()
  const enabled = !!Form.useWatch('enabled', form)
  const mode = Form.useWatch('mode', form) ?? 'anonymous'
  const [testRes, setTestRes] = useState<IntegrationTestResult | null>(null)

  useEffect(() => {
    if (!item) return
    const cfg = item.config ?? {}
    const m = String(cfg.mode ?? 'anonymous')
    form.setFieldsValue({
      enabled: item.enabled,
      url: String(cfg.url ?? ''),
      namespace: String(cfg.namespace ?? ''),
      tokenRealm: String(cfg.tokenRealm ?? ''),
      mode: m in R.modes ? m : 'anonymous',
      caCertPem: String(cfg.caCertPem ?? ''),
      allowInsecureHttp: Boolean(cfg.allowInsecureHttp),
      username: '',
      password: '',
      token: '',
    })
  }, [item, form])

  const save = useAction(
    (vals: RegistryFormVals) => {
      let credentials: Record<string, unknown> | undefined
      if (vals.mode === 'basic' && (vals.username?.trim() || vals.password)) {
        credentials = { username: vals.username?.trim(), password: vals.password }
      } else if (vals.mode === 'bearer' && vals.token?.trim()) {
        credentials = { token: vals.token.trim() }
      }
      return adminApi.savePlatformIntegration('oci_registry', {
        enabled: vals.enabled,
        config: {
          url: vals.url.trim(),
          namespace: vals.namespace.trim(),
          tokenRealm: vals.tokenRealm.trim(),
          mode: vals.mode,
          caCertPem: (vals.caCertPem ?? '').trim(),
          allowInsecureHttp: !!vals.allowInsecureHttp,
        },
        credentials,
      })
    },
    {
      invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
      success: R.saved,
      form,
      fieldMap: {
        'config.url': 'url',
        'config.namespace': 'namespace',
        'config.tokenRealm': 'tokenRealm',
        'config.mode': 'mode',
        'config.caCertPem': 'caCertPem',
        credentials: mode === 'bearer' ? 'token' : 'password',
      },
      errorToast: false,
      onSuccess: () => setTestRes(null),
    },
  )

  const test = useAction(() => adminApi.testPlatformIntegration('oci_registry'), {
    invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
    errorToast: false,
    onSuccess: (res) => setTestRes(res),
  })

  return (
    <div className={s.section}>
      <div className="flex flex-col gap-4">
        <SectionTitle
          topic="repository"
          extra={item && <Status domain="integration" value={item.status} />}
        >
          {I.registry.title}
        </SectionTitle>
        <span className="text-13 text-muted-foreground">{I.registry.desc}</span>
        {testRes && (
          <Notice type={testRes.ok ? 'success' : 'error'}>
            {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
          </Notice>
        )}
        {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
        <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="url" label={R.url} rules={requiredWhen(enabled, R.url)}>
            <Input placeholder={R.urlPlaceholder} />
          </Form.Item>
          <Form.Item name="namespace" label={R.namespace}>
            <Input placeholder={R.namespacePlaceholder} />
          </Form.Item>
          <Form.Item name="tokenRealm" label={R.tokenRealm}>
            <Input placeholder={R.tokenRealmPlaceholder} />
          </Form.Item>
          <Form.Item name="mode" label={R.mode} extra={R.credHint}>
            <Select options={Object.entries(R.modes).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          {mode === 'basic' && (
            <>
              <Form.Item
                name="username"
                label={R.username}
                extra={item?.hasCredentials ? C.secretHint : undefined}
              >
                <Input autoComplete="off" />
              </Form.Item>
              <Form.Item
                name="password"
                label={R.password}
                extra={item?.hasCredentials ? C.secretHint : undefined}
              >
                <PasswordInput autoComplete="new-password" />
              </Form.Item>
            </>
          )}
          {mode === 'bearer' && (
            <Form.Item
              name="token"
              label={R.token}
              extra={item?.hasCredentials ? C.secretHint : undefined}
            >
              <PasswordInput autoComplete="new-password" />
            </Form.Item>
          )}
          <Form.Item name="caCertPem" label={R.caCert}>
            <Textarea rows={3} placeholder={R.caCertPlaceholder} />
          </Form.Item>
          <Form.Item
            name="allowInsecureHttp"
            label={R.allowHttp}
            valuePropName="checked"
            extra={R.allowHttpHelp}
          >
            <Switch />
          </Form.Item>
          {canWrite && (
            <FormActions>
              {item?.configured && (
                <Button variant="outline" loading={test.isPending} onClick={() => test.mutate()}>
                  {C.test}
                </Button>
              )}
              <Button type="submit" loading={save.isPending}>
                {C.save}
              </Button>
            </FormActions>
          )}
        </SettingsForm>
      </div>
    </div>
  )
}
