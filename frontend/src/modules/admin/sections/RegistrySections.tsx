// 镜像仓库：平台默认的在“集成配置”，环境自己的在“环境详情”。两处的字段一样，存在不同的接口。
import { useEffect, useState } from 'react'
import type { EnvRegistrySettingsRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import {
  adminApi,
  adminKeys,
  useEnvRegistry,
  usePlatformIntegrations,
  type IntegrationTestResult,
} from '../api'
import s from '../admin.module.css'
import {
  Button,
  ErrorState,
  Form,
  FormActions,
  type FormInstance,
  Input,
  Loading,
  Notice,
  PasswordInput,
  SectionTitle,
  Select,
  SettingsForm,
  Status,
  Switch,
  Tag,
  Textarea,
} from '@/kit'

const I = msg.admin.integrations.registry
const R = msg.admin.env.registry
const C = msg.admin.common

interface Values {
  enabled: boolean
  url: string
  namespace: string
  tokenRealm: string
  mode: string
  username: string
  password: string
  token: string
  caCertPem: string
  allowInsecureHttp: boolean
}

/** 已保存的设置填进表单；凭据不回显，每次都是空的。 */
function initial(enabled: boolean, saved: Record<string, unknown> = {}): Values {
  const text = (key: string) => String(saved[key] ?? '')
  return {
    enabled,
    url: text('url'),
    namespace: text('namespace'),
    tokenRealm: text('tokenRealm'),
    mode: text('mode') || 'anonymous',
    username: '',
    password: '',
    token: '',
    caCertPem: text('caCertPem'),
    allowInsecureHttp: !!saved.allowInsecureHttp,
  }
}

/** 凭据留空表示沿用已保存的。 */
function credentials(v: Values): EnvRegistrySettingsRequest['credentials'] {
  if (v.mode === 'basic' && (v.username.trim() || v.password))
    return { username: v.username.trim(), password: v.password }
  if (v.mode === 'bearer' && v.token.trim()) return { token: v.token.trim() }
}

const config = (v: Values) => ({
  url: v.url.trim(),
  namespace: v.namespace.trim(),
  tokenRealm: v.tokenRealm.trim(),
  mode: v.mode,
  caCertPem: v.caCertPem.trim(),
  allowInsecureHttp: v.allowInsecureHttp,
})

function RegistryFields({
  form,
  required,
  hasCredentials,
}: {
  form: FormInstance<Values>
  required: boolean
  hasCredentials: boolean
}) {
  const mode = Form.useWatch('mode', form)
  const kept = hasCredentials ? C.secretHint : undefined
  return (
    <>
      <Form.Item
        name="url"
        label={R.url}
        rules={[{ required, message: msg.common.fieldRequired(R.url) }]}
      >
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
      <Form.Item name="username" label={R.username} extra={kept} hidden={mode !== 'basic'}>
        <Input autoComplete="off" />
      </Form.Item>
      <Form.Item name="password" label={R.password} extra={kept} hidden={mode !== 'basic'}>
        <PasswordInput autoComplete="new-password" />
      </Form.Item>
      <Form.Item name="token" label={R.token} extra={kept} hidden={mode !== 'bearer'}>
        <PasswordInput autoComplete="new-password" />
      </Form.Item>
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
    </>
  )
}

/** 平台接口的字段在 config 下面；整份凭据的错误标在密钥那一项。 */
const fieldOf = (form: FormInstance<Values>) => (field: string) => {
  if (field !== 'credentials') return field.replace(/^(config|credentials)\./, '')
  return form.getFieldValue('mode') === 'bearer' ? 'token' : 'password'
}

/** 平台默认镜像仓库：没有自己设置仓库的环境用它。 */
export function PlatformRegistrySection() {
  const canWrite = usePermissions(undefined).has('system.integration:write')
  const list = usePlatformIntegrations()
  const item = list.data?.items.find((x) => x.kind === 'oci_registry')
  const [form] = Form.useForm<Values>()
  const enabled = !!Form.useWatch('enabled', form)
  const [result, setResult] = useState<IntegrationTestResult>()
  useEffect(() => {
    if (item) form.setFieldsValue(initial(item.enabled, item.config))
  }, [item, form])

  const changed = [adminKeys.integrationsList, adminKeys.integrationsStatus]
  const save = useAction(
    (v: Values) =>
      adminApi.savePlatformIntegration('oci_registry', {
        enabled: v.enabled,
        config: config(v),
        credentials: credentials(v),
      }),
    {
      invalidate: changed,
      success: R.saved,
      form,
      fieldMap: fieldOf(form),
      errorToast: false,
      onSuccess: () => setResult(undefined),
    },
  )
  const test = useAction(() => adminApi.testPlatformIntegration('oci_registry'), {
    invalidate: changed,
    onSuccess: setResult,
  })

  if (!item)
    return list.error ? (
      <ErrorState error={list.error} onRetry={() => void list.refetch()} />
    ) : (
      <div className={s.section}>
        <Loading />
      </div>
    )
  return (
    <div className={s.section}>
      <SectionTitle
        hint={I.desc}
        topic="repository"
        extra={<Status domain="integration" value={item.status} />}
      >
        {I.title}
      </SectionTitle>
      {result && (
        <Notice type={result.ok ? 'success' : 'error'}>
          {C.testResultLine(result.ok, result.message, result.latencyMs)}
        </Notice>
      )}
      <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        {/* 关着的连接可以什么都不填，打开后没有地址连不上 */}
        <RegistryFields form={form} required={enabled} hasCredentials={item.hasCredentials} />
        {canWrite && (
          <FormActions>
            {item.configured && (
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

/** 环境自己的镜像仓库。没有单独设置时显示正在用的平台默认值，保存后成为环境自己的。 */
export function EnvRegistrySection({ envId }: { envId: string }) {
  const perms = usePermissions(envId)
  const canWrite = perms.has('env.settings:write') || perms.has('system.environment:write')
  const query = useEnvRegistry(envId)
  const registry = query.data
  const [form] = Form.useForm<Values>()
  useEffect(() => {
    if (registry) form.setFieldsValue(initial(true, { ...registry }))
  }, [registry, form])

  const save = useAction(
    (v: Values) =>
      adminApi.saveEnvRegistry(envId, {
        ...config(v),
        revision: registry?.source === 'environment' ? registry.revision : 0,
        credentials: credentials(v),
      }),
    {
      invalidate: [adminKeys.envRegistry(envId)],
      success: R.saved,
      form,
      fieldMap: fieldOf(form),
      errorToast: false,
    },
  )

  if (!registry)
    return query.error ? (
      <ErrorState error={query.error} onRetry={() => void query.refetch()} />
    ) : (
      <div className={s.section}>
        <Loading />
      </div>
    )
  return (
    <div className={s.section}>
      <SectionTitle
        topic="repository"
        extra={
          <Tag>
            {C.sourceTag(R.sourceLabel, labelOf(C.sourceLabels, registry.source, 'admin.source'))}
          </Tag>
        }
      >
        {R.title}
      </SectionTitle>
      {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
      <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        <RegistryFields form={form} required hasCredentials={registry.hasCredentials} />
        {canWrite && (
          <FormActions>
            <Button type="submit" loading={save.isPending}>
              {C.save}
            </Button>
          </FormActions>
        )}
      </SettingsForm>
    </div>
  )
}
