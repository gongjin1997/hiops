// 集成配置 · 执行通道（Salt）、默认上游服务模板与单点登录（OIDC / LDAP）分区（docs/design/页面设计.md 7.10、R1）。
import { useEffect, useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import {
  adminApi,
  adminKeys,
  usePlatformIntegrations,
  useSSOProviders,
  useSystemSettingsAll,
  type SSOProviderView,
  type UpstreamDefaultItem,
} from '../api'
import { parseLineList } from '../util'
import s from '../admin.module.css'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormActions,
  FormDrawer,
  Hint,
  Input,
  Mono,
  Notice,
  NumberInput,
  PasswordInput,
  RowActions,
  SectionTitle,
  Select,
  SettingsForm,
  StatusDot,
  Switch,
  Textarea,
  useConfirm,
} from '@/kit'

const I = msg.admin.integrations
const C = msg.admin.common

/** 启用后才必填（同对象存储）。 */
const requiredWhen = (on: boolean, label: string) => [
  { required: on, message: msg.common.fieldRequired(label) },
]

export function IntegrationsSaltSection() {
  const perms = usePermissions(undefined)
  const canWrite = perms.has('system.integration:write')
  const all = useSystemSettingsAll()
  const [form] = Form.useForm<{ errorKeywords: string }>()

  useEffect(() => {
    if (!all.data?.salt) return
    form.setFieldsValue({ errorKeywords: (all.data.salt.errorKeywords ?? []).join('\n') })
  }, [all.data, form])

  const save = useAction(
    (v: { errorKeywords?: string }) =>
      adminApi.saveSaltSettings({ errorKeywords: parseLineList(v.errorKeywords ?? '') }),
    {
      invalidate: [adminKeys.settingsAll, adminKeys.integrationsStatus],
      success: C.saved,
      form,
      errorToast: false,
    },
  )

  return (
    <div className={s.section}>
      <div className="flex flex-col gap-4">
        <SectionTitle>{I.salt.title}</SectionTitle>
        <Hint>{I.salt.desc}</Hint>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
          <Form.Item name="errorKeywords" label={I.salt.keywords}>
            <Textarea rows={8} placeholder={I.salt.keywordsPlaceholder} />
          </Form.Item>
          {canWrite && (
            <FormActions>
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

export function IntegrationsUpstreamsSection() {
  const perms = usePermissions(undefined)
  const confirm = useConfirm()
  const canWrite = perms.has('system.integration:write')
  const list = usePlatformIntegrations()
  const item = list.data?.items.find((x) => x.kind === 'upstream_defaults')
  const items: UpstreamDefaultItem[] = Array.isArray(item?.config?.items)
    ? (item?.config?.items as UpstreamDefaultItem[])
    : []

  const [drawer, setDrawer] = useState<{ open: boolean; editing: UpstreamDefaultItem | null }>({
    open: false,
    editing: null,
  })

  const persist = useAction(
    (nextItems: UpstreamDefaultItem[]) =>
      adminApi.savePlatformIntegration('upstream_defaults', {
        enabled: nextItems.length > 0,
        config: { items: nextItems },
      }),
    {
      invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
      success: C.saved,
      errorToast: false,
      onSuccess: () => setDrawer({ open: false, editing: null }),
    },
  )

  const columns: Column<UpstreamDefaultItem>[] = [
    {
      key: 'alias',
      title: I.upstreams.cols.alias,
      width: 148,
      render: (_, r) => <Mono>{r.alias}</Mono>,
    },
    {
      key: 'name',
      title: I.upstreams.cols.name,
      width: 148,
      render: (_, r) => <span className="font-semibold">{r.name || r.alias}</span>,
    },
    { key: 'url', title: I.upstreams.cols.baseUrl, render: (_, r) => <Mono>{r.baseUrl}</Mono> },
    {
      key: 'timeout',
      title: I.upstreams.cols.timeout,
      width: 112,
      defaultHidden: true,
      align: 'right',
      render: (_, r) => r.timeoutMs ?? 15000,
    },
    {
      key: 'health',
      title: I.upstreams.cols.health,
      width: 132,
      defaultHidden: true,
      render: (_, r) => <Mono>{r.healthCheckPath || msg.common.empty}</Mono>,
    },
    {
      key: 'enabled',
      title: I.upstreams.cols.enabled,
      width: 96,
      render: (_, r) => (
        <StatusDot tone={r.enabled ? 'success' : 'neutral'}>
          {r.enabled ? C.enabled : C.disabled}
        </StatusDot>
      ),
    },
    {
      key: 'ops',
      title: I.upstreams.cols.actions,
      width: 132,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: 'edit', label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
              {
                key: 'del',
                label: C.delete,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: C.delete,
                    content: r.alias,
                    okText: C.delete,
                    danger: true,
                    onOk: () => persist.mutateAsync(items.filter((x) => x.alias !== r.alias)),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  return (
    <>
      <DataTable<UpstreamDefaultItem>
        id="admin.platformUpstreams"
        toolbar={{
          updatedAt: list.dataUpdatedAt || undefined,
          onRefresh: () => void list.refetch(),
          refreshing: list.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({ open: true, editing: null })}>
              <Plus aria-hidden />
              {I.upstreams.add}
            </Button>
          ),
        }}
        variant="bare"
        rowKey={(r) => r.alias}
        columns={columns}
        data={items}
        query={list}
        empty={{ title: I.upstreams.emptyTitle, description: I.upstreams.desc }}
      />
      <UpstreamDrawer
        open={drawer.open}
        editing={drawer.editing}
        submitting={persist.isPending}
        error={persist.error}
        onClose={() => setDrawer({ open: false, editing: null })}
        onSave={(val) => {
          const next = drawer.editing
            ? items.map((x) => (x.alias === drawer.editing!.alias ? val : x))
            : [...items, val]
          persist.mutate(next)
        }}
      />
    </>
  )
}

function UpstreamDrawer({
  open,
  editing,
  submitting,
  error,
  onClose,
  onSave,
}: {
  open: boolean
  editing: UpstreamDefaultItem | null
  submitting: boolean
  error: unknown
  onClose: () => void
  onSave: (v: UpstreamDefaultItem) => void
}) {
  const [form] = Form.useForm<UpstreamDefaultItem>()
  useEffect(() => {
    if (!open) return
    form.setFieldsValue(
      editing
        ? { ...editing }
        : {
            alias: '',
            name: '',
            baseUrl: '',
            timeoutMs: 15000,
            healthCheckPath: '',
            description: '',
            enabled: true,
          },
    )
  }, [open, editing, form])

  return (
    <FormDrawer
      open={open}
      size={480}
      title={editing ? I.upstreams.editTitle(editing.alias) : I.upstreams.add}
      submitText={C.save}
      submitting={submitting}
      onClose={onClose}
      onSubmit={() =>
        void form
          .validateFields()
          .then((v) => onSave({ ...v, alias: v.alias.trim(), baseUrl: v.baseUrl.trim() }))
      }
    >
      <Form form={form}>
        {!!error && <Notice type="error">{errorText(error)}</Notice>}
        <Form.Item
          name="alias"
          label={I.upstreams.aliasLabel}
          rules={[{ required: true, message: I.upstreams.aliasRequired }]}
        >
          <Input placeholder={I.upstreams.aliasPlaceholder} disabled={!!editing} maxLength={64} />
        </Form.Item>
        <Form.Item name="name" label={I.upstreams.nameLabel}>
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item
          name="baseUrl"
          label={I.upstreams.baseUrlLabel}
          extra={I.upstreams.baseUrlHelp}
          rules={[{ required: true, message: I.upstreams.baseUrlRequired }]}
        >
          <Input placeholder={I.upstreams.baseUrlPlaceholder} />
        </Form.Item>
        <Form.Item name="timeoutMs" label={I.upstreams.timeoutLabel}>
          <NumberInput min={100} max={300000} />
        </Form.Item>
        <Form.Item name="healthCheckPath" label={I.upstreams.healthLabel}>
          <Input placeholder={I.upstreams.healthPlaceholder} />
        </Form.Item>
        <Form.Item name="description" label={I.upstreams.descLabel}>
          <Textarea rows={2} maxLength={256} />
        </Form.Item>
        <Form.Item name="enabled" label={I.upstreams.cols.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}

export function IntegrationsSSOSection() {
  const perms = usePermissions(undefined)
  const canRead = perms.has('system.user:read')
  const canWrite = perms.has('system.user:write')
  const sso = useSSOProviders(canRead)
  const oidc = sso.data?.items.find((x) => x.kind === 'oidc')
  const ldap = sso.data?.items.find((x) => x.kind === 'ldap')

  return (
    <div className={s.section}>
      <SectionTitle>{I.sso.title}</SectionTitle>
      <Hint>{I.sso.desc}</Hint>
      <OIDCForm item={oidc} canWrite={canWrite} />
      <div className="mx-0 my-2 h-px bg-border" />
      <LDAPForm item={ldap} canWrite={canWrite} />
    </div>
  )
}

interface OIDCFormVals {
  enabled: boolean
  name: string
  autoProvision: boolean
  issuer: string
  clientId: string
  redirectUri: string
  authorizationEndpoint: string
  tokenEndpoint: string
  jwksUri: string
  idTokenSigningAlg: string
  secret: string
}

function OIDCForm({ item, canWrite }: { item?: SSOProviderView; canWrite: boolean }) {
  const [form] = Form.useForm<OIDCFormVals>()
  const enabled = !!Form.useWatch('enabled', form)
  useEffect(() => {
    if (!item) return
    const c = item.config ?? {}
    form.setFieldsValue({
      enabled: item.enabled,
      name: item.name || 'OIDC',
      autoProvision: item.autoProvision,
      issuer: String(c.issuer ?? ''),
      clientId: String(c.clientId ?? ''),
      redirectUri: String(c.redirectUri ?? ''),
      authorizationEndpoint: String(c.authorizationEndpoint ?? ''),
      tokenEndpoint: String(c.tokenEndpoint ?? ''),
      jwksUri: String(c.jwksUri ?? ''),
      idTokenSigningAlg: String(c.idTokenSigningAlg || 'RS256'),
      secret: '',
    })
  }, [item, form])

  const save = useAction(
    (v: OIDCFormVals) =>
      adminApi.saveSSOProvider('oidc', {
        name: v.name.trim() || 'OIDC',
        enabled: v.enabled,
        autoProvision: v.autoProvision,
        config: {
          issuer: v.issuer.trim(),
          clientId: v.clientId.trim(),
          redirectUri: v.redirectUri.trim(),
          authorizationEndpoint: v.authorizationEndpoint.trim(),
          tokenEndpoint: v.tokenEndpoint.trim(),
          jwksUri: v.jwksUri.trim(),
          idTokenSigningAlg: v.idTokenSigningAlg || 'RS256',
        },
        secret: v.secret ? v.secret : undefined,
        groupMapping: item?.groupMapping ?? {},
      }),
    {
      invalidate: [adminKeys.sso, adminKeys.integrationsStatus],
      success: I.sso.saved,
      form,
      fieldMap: (f) => (f.startsWith('config.') ? f.slice('config.'.length) : undefined),
      errorToast: false,
    },
  )

  return (
    <div className="flex flex-col gap-4">
      <SectionTitle>{I.sso.oidc}</SectionTitle>
      <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={I.sso.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="name" label={I.sso.name}>
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="autoProvision" label={I.sso.autoProvision} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="issuer" label={I.sso.issuer} rules={requiredWhen(enabled, I.sso.issuer)}>
          <Input />
        </Form.Item>
        <Form.Item
          name="clientId"
          label={I.sso.clientId}
          rules={requiredWhen(enabled, I.sso.clientId)}
        >
          <Input />
        </Form.Item>
        <Form.Item name="redirectUri" label={I.sso.redirectUri}>
          <Input />
        </Form.Item>
        <Form.Item name="idTokenSigningAlg" label={I.sso.signingAlg}>
          <Select options={['RS256', 'ES256', 'HS256'].map((value) => ({ value, label: value }))} />
        </Form.Item>
        <Form.Item name="authorizationEndpoint" label={I.sso.authEndpoint}>
          <Input />
        </Form.Item>
        <Form.Item name="tokenEndpoint" label={I.sso.tokenEndpoint}>
          <Input />
        </Form.Item>
        <Form.Item name="jwksUri" label={I.sso.jwksUri}>
          <Input />
        </Form.Item>
        <Form.Item
          name="secret"
          label={I.sso.clientSecret}
          extra={item?.hasSecret ? C.secretHint : undefined}
        >
          <PasswordInput autoComplete="new-password" />
        </Form.Item>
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

interface LDAPFormVals {
  enabled: boolean
  name: string
  autoProvision: boolean
  url: string
  baseDn: string
  userDnTemplate: string
  bindDn: string
  userFilter: string
  secret: string
}

function LDAPForm({ item, canWrite }: { item?: SSOProviderView; canWrite: boolean }) {
  const [form] = Form.useForm<LDAPFormVals>()
  const enabled = !!Form.useWatch('enabled', form)
  useEffect(() => {
    if (!item) return
    const c = item.config ?? {}
    form.setFieldsValue({
      enabled: item.enabled,
      name: item.name || 'LDAP',
      autoProvision: item.autoProvision,
      url: String(c.url ?? ''),
      baseDn: String(c.baseDn ?? ''),
      userDnTemplate: String(c.userDnTemplate ?? ''),
      bindDn: String(c.bindDn ?? ''),
      userFilter: String(c.userFilter ?? ''),
      secret: '',
    })
  }, [item, form])

  const save = useAction(
    (v: LDAPFormVals) =>
      adminApi.saveSSOProvider('ldap', {
        name: v.name.trim() || 'LDAP',
        enabled: v.enabled,
        autoProvision: v.autoProvision,
        config: {
          url: v.url.trim(),
          baseDn: v.baseDn.trim(),
          userDnTemplate: v.userDnTemplate.trim(),
          bindDn: v.bindDn.trim(),
          userFilter: v.userFilter.trim(),
        },
        secret: v.secret ? v.secret : undefined,
        groupMapping: item?.groupMapping ?? {},
      }),
    {
      invalidate: [adminKeys.sso, adminKeys.integrationsStatus],
      success: I.sso.saved,
      form,
      fieldMap: (f) => (f.startsWith('config.') ? f.slice('config.'.length) : undefined),
      errorToast: false,
    },
  )

  return (
    <div className="flex flex-col gap-4">
      <SectionTitle>{I.sso.ldap}</SectionTitle>
      <SettingsForm form={form} disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={I.sso.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="name" label={I.sso.name}>
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="autoProvision" label={I.sso.autoProvision} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="url" label={I.sso.ldapUrl} rules={requiredWhen(enabled, I.sso.ldapUrl)}>
          <Input placeholder={I.sso.ldapUrlPlaceholder} />
        </Form.Item>
        <Form.Item name="baseDn" label={I.sso.baseDn} rules={requiredWhen(enabled, I.sso.baseDn)}>
          <Input />
        </Form.Item>
        <Form.Item name="userDnTemplate" label={I.sso.userDnTemplate}>
          <Input />
        </Form.Item>
        <Form.Item name="bindDn" label={I.sso.bindDn}>
          <Input />
        </Form.Item>
        <Form.Item
          name="secret"
          label={I.sso.bindPassword}
          extra={item?.hasSecret ? C.secretHint : undefined}
        >
          <PasswordInput autoComplete="new-password" />
        </Form.Item>
        <Form.Item name="userFilter" label={I.sso.userFilter}>
          <Input />
        </Form.Item>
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
