// 环境详情 · 接口调用规则、容器集群与交付文件分区（页面设计「环境管理」、D1、R1、R2）。
import { Fragment, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { ChevronRight, Folder, Plus, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import type { ClusterAccess, useClusterQuery } from '../cluster/access'
import { denied, useClusterAction } from '../cluster/action'
import { cluster as KC } from '../integrationMessages.json'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf, statusOf } from '@/lib/status'
import {
  adminApi,
  adminKeys,
  deliveryFileDownloadUrl,
  useEnvApiCallRules,
  useEnvDeliveryFiles,
  type useEnvIntegration,
  type APICallRule,
  type APICallRuleInput,
  type DeliveryFileEntry,
  type IntegrationView,
} from '../api'
import { formatBytes } from '../util'
import s from '../admin.module.css'

import { useQueryClient } from '@tanstack/react-query'
import { isApiError } from '@/lib/request/errors'
import type { FilesAccess } from '../deliveryFiles/access'
import { ancestors, fingerprint, type Directory, type Position } from '../deliveryFiles/model'
import { useChange } from '../deliveryFiles/useChange'
import Files from '../deliveryFiles/messages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  EmptyState,
  ErrorState,
  FileButton,
  FileField,
  ForbiddenState,
  Form,
  FormActions,
  FormDrawer,
  useDraftChanges,
  FormModal,
  Hint,
  Input,
  Loading,
  Mono,
  NameLink,
  Notice,
  NumberInput,
  PasswordInput,
  Radio,
  RadioGroup,
  RowActions,
  SectionTitle,
  Select,
  SettingsForm,
  StatusDot,
  Switch,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

const A = msg.admin.env.apicall
const K = msg.admin.env.k8s
const F = msg.admin.env.files
const C = msg.admin.common

export function EnvApiCallSection({ envId }: { envId: string }) {
  const perms = usePermissions(envId)
  const confirm = useConfirm()
  const canWrite = perms.has('env.settings:write') || perms.has('system.environment:write')
  const rules = useEnvApiCallRules(envId)
  const [drawer, setDrawer] = useState<{ open: boolean; editing: APICallRule | null }>({
    open: false,
    editing: null,
  })

  const del = useAction((id: string) => adminApi.deleteApiCallRule(envId, id), {
    invalidate: [adminKeys.envApiCallRules(envId)],
    success: C.deleted,
  })

  const columns: Column<APICallRule>[] = [
    {
      key: 'name',
      title: A.cols.name,
      render: (_, r) => <span className="font-medium">{r.name}</span>,
    },
    { key: 'prefix', title: A.cols.prefix, render: (_, r) => <Mono>{r.httpsPrefix}</Mono> },
    {
      key: 'auth',
      title: A.cols.auth,
      width: 148,
      render: (_, r) => <Tag>{labelOf(A.authTypes, r.authType, 'admin.authType')}</Tag>,
    },
    {
      key: 'creds',
      title: A.cols.creds,
      width: 96,
      render: (_, r) =>
        r.authType === 'none' ? msg.common.empty : r.hasCredentials ? C.configured : C.unconfigured,
    },
    {
      key: 'updated',
      title: A.cols.updated,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: A.cols.actions,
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
                    title: A.deleteTitle(r.name),
                    content: A.deleteBody,
                    okText: C.delete,
                    danger: true,
                    onOk: () => del.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  return (
    <>
      <DataTable<APICallRule>
        id="admin.envApiCalls"
        toolbar={{
          updatedAt: rules.dataUpdatedAt || undefined,
          onRefresh: () => void rules.refetch(),
          refreshing: rules.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({ open: true, editing: null })}>
              <Plus aria-hidden />
              {A.add}
            </Button>
          ),
        }}
        variant="bare"
        rowKey={(r) => r.id}
        columns={columns}
        data={rules.data?.items ?? []}
        query={rules}
        empty={{ title: A.emptyTitle, description: A.emptyDesc }}
      />
      <ApiCallRuleDrawer
        envId={envId}
        open={drawer.open}
        editing={drawer.editing}
        onClose={() => setDrawer({ open: false, editing: null })}
      />
    </>
  )
}

interface ApiRuleFormVals {
  name: string
  httpsPrefix: string
  authType: APICallRule['authType']
  token?: string
  username?: string
  password?: string
  secret?: string
}

function ApiCallRuleDrawer({
  envId,
  open,
  editing,
  onClose,
}: {
  envId: string
  open: boolean
  editing: APICallRule | null
  onClose: () => void
}) {
  const [form] = Form.useForm<ApiRuleFormVals>()
  const draft = useDraftChanges(open)
  const authType = Form.useWatch('authType', form) ?? 'none'

  useEffect(() => {
    if (!open) return
    form.setFieldsValue(
      editing
        ? {
            name: editing.name,
            httpsPrefix: editing.httpsPrefix,
            authType: editing.authType,
            token: '',
            username: '',
            password: '',
            secret: '',
          }
        : {
            name: '',
            httpsPrefix: '',
            authType: 'none',
            token: '',
            username: '',
            password: '',
            secret: '',
          },
    )
  }, [open, editing, form])

  const save = useAction(
    (vals: ApiRuleFormVals) => {
      const payload: APICallRuleInput = {
        name: vals.name.trim(),
        httpsPrefix: vals.httpsPrefix.trim(),
        authType: vals.authType,
        credentials: {
          token: vals.token?.trim() || undefined,
          username: vals.username?.trim() || undefined,
          password: vals.password || undefined,
          secret: vals.secret || undefined,
        },
      }
      return editing
        ? adminApi.updateApiCallRule(envId, editing.id, payload)
        : adminApi.createApiCallRule(envId, payload)
    },
    {
      invalidate: [adminKeys.envApiCallRules(envId)],
      success: A.saved,
      form,
      fieldMap: {
        'credentials.token': 'token',
        'credentials.username': 'username',
        'credentials.password': 'password',
        'credentials.secret': 'secret',
      },
      errorToast: false,
      onSuccess: onClose,
    },
  )

  return (
    <FormDrawer
      open={open}
      dirty={draft.dirty}
      size={480}
      title={editing ? A.editTitle(editing.name) : A.add}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        scrollToFirstError
        onValuesChange={draft.markDirty}
        onFinish={(values) => {
          if (!save.isPending) save.mutate(values)
        }}
      >
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item
          name="name"
          label={A.nameLabel}
          rules={[{ required: true, message: A.nameRequired }]}
        >
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item
          name="httpsPrefix"
          label={A.prefixLabel}
          extra={A.desc}
          rules={[{ required: true, message: A.prefixRequired }]}
        >
          <Input placeholder={A.prefixPlaceholder} />
        </Form.Item>
        <Form.Item name="authType" label={A.authLabel}>
          <Select
            options={Object.entries(A.authTypes).map(([value, label]) => ({ value, label }))}
          />
        </Form.Item>
        {authType === 'bearer' && (
          <Form.Item
            name="token"
            label={A.tokenLabel}
            extra={editing?.hasCredentials ? C.secretHint : undefined}
          >
            <PasswordInput autoComplete="new-password" />
          </Form.Item>
        )}
        {authType === 'basic' && (
          <>
            <Form.Item
              name="username"
              label={A.usernameLabel}
              extra={editing?.hasCredentials ? C.secretHint : undefined}
            >
              <Input autoComplete="off" />
            </Form.Item>
            <Form.Item
              name="password"
              label={A.passwordLabel}
              extra={editing?.hasCredentials ? C.secretHint : undefined}
            >
              <PasswordInput autoComplete="new-password" />
            </Form.Item>
          </>
        )}
        {authType === 'hmac_sha256' && (
          <Form.Item
            name="secret"
            label={A.secretLabel}
            extra={editing?.hasCredentials ? C.secretHint : undefined}
          >
            <PasswordInput autoComplete="new-password" />
          </Form.Item>
        )}
      </Form>
    </FormDrawer>
  )
}

interface K8sFormVals {
  enabled: boolean
  apiServer: string
  namespace: string
  imageRegistryHost: string
  rolloutTimeoutSeconds: number
  allowInsecureTls: boolean
  caCertPem: string
  bearerToken: string
  kubeconfig: string
}

type ClusterQuery = ReturnType<typeof useEnvIntegration>

export function clusterStatus(envId: string, query: ClusterQuery) {
  const data = query.data
  if (query.error || !data || data.scope !== envId || data.kind !== 'k8s_cluster') return
  if (data.source !== 'environment' && data.source !== 'unconfigured') return
  const status = data.source === 'environment' ? data.status : 'unconfigured'
  if (!Object.hasOwn(C.statusLabels, status)) return
  return statusOf('integration', status)
}

export function EnvK8sSection({
  access,
  query,
}: {
  access: ClusterAccess
  query: ReturnType<typeof useClusterQuery>
}) {
  const action = useClusterAction(access, query)
  const data = query.data
  const status = clusterStatus(access.id, query)
  if (query.isFetching || query.isLoading)
    return (
      <div className={s.section} aria-busy>
        <Loading />
      </div>
    )
  if (denied(query.error) || action.denied)
    return (
      <div className={s.section}>
        <ForbiddenState description={KC.denied} />
        <Button variant="outline" onClick={access.refresh}>
          {msg.common.retry}
        </Button>
      </div>
    )
  if (action.uncertain)
    return <ErrorState error={null} title={KC.unconfirmed} onRetry={action.retry} />
  if (!status || !data || query.error) return <ErrorState error={null} onRetry={action.retry} />
  const canWrite = access.write

  return (
    <div className={s.section}>
      <SectionTitle topic="target" extra={<StatusDot tone={status.tone}>{status.label}</StatusDot>}>
        {K.title}
      </SectionTitle>
      <Hint>{K.desc}</Hint>
      {data.source === 'environment' ? (
        <DescriptionList
          columns={2}
          items={[
            { label: KC.credential, value: data.hasCredentials ? C.configured : C.unconfigured },
            { label: C.updatedAt, value: <Time value={data.updatedAt} /> },
            { label: C.lastTestedAt, value: <Time value={data.lastTestedAt} /> },
            {
              label: C.lastTestMessage,
              value:
                data.lastTestStatus === 'failed'
                  ? KC.failed
                  : data.lastTestStatus === 'passed'
                    ? C.testPassed
                    : undefined,
            },
          ]}
        />
      ) : (
        !canWrite && <Notice>{KC.missing}</Notice>
      )}
      {canWrite && <ClusterForm key={data.updatedAt ?? data.source} data={data} action={action} />}
    </div>
  )
}

function ClusterForm({
  data,
  action,
}: {
  data: IntegrationView
  action: ReturnType<typeof useClusterAction>
}) {
  const confirm = useConfirm()
  const [form] = Form.useForm<K8sFormVals>()
  const [inputMode, setInputMode] = useState<'kubeconfig' | 'manual'>('kubeconfig')
  const [dirty, setDirty] = useState(false)
  useUnsavedGuard(dirty)
  const cfg = data.config ?? {}
  const enabled = Form.useWatch('enabled', form) ?? (data.enabled || data.source !== 'environment')
  const server = Form.useWatch('apiServer', form)?.trim()
  const newServer = !!server && server !== cfg.apiServer
  const initial: K8sFormVals = {
    enabled: data.enabled || data.source !== 'environment',
    apiServer: '',
    namespace: String(cfg.namespace ?? 'default'),
    imageRegistryHost: String(cfg.imageRegistryHost ?? ''),
    rolloutTimeoutSeconds: Number(cfg.rolloutTimeoutSeconds ?? 600) || 600,
    allowInsecureTls: Boolean(cfg.allowInsecureTls),
    caCertPem: '',
    bearerToken: '',
    kubeconfig: '',
  }

  const reader = useRef<FileReader | null>(null)
  useLayoutEffect(() => () => reader.current?.abort(), [])
  const save = () => {
    reader.current?.abort()
    const vals = form.getFieldsValue()
    const kubeconfig = inputMode === 'kubeconfig' ? vals.kubeconfig?.trim() : ''
    const bearerToken = inputMode === 'manual' ? vals.bearerToken?.trim() : ''
    const creds = kubeconfig ? { kubeconfig } : bearerToken ? { bearerToken } : undefined
    // 后端优先使用 config 内的地址与 CA；上传新的 kubeconfig 时交由后端从新文件提取。
    void action.run({
      enabled: vals.enabled,
      config: {
        apiServer: kubeconfig ? '' : vals.apiServer?.trim() || cfg.apiServer || '',
        namespace: vals.namespace.trim(),
        imageRegistryHost: vals.imageRegistryHost.trim(),
        rolloutTimeoutSeconds: vals.rolloutTimeoutSeconds || 600,
        allowInsecureTls: vals.allowInsecureTls ?? initial.allowInsecureTls,
        caCertPem: kubeconfig ? '' : vals.caCertPem?.trim() || cfg.caCertPem || '',
      },
      credentials: creds,
    })
  }

  const reset = () => {
    reader.current?.abort()
    action.reset()
    form.resetFields()
    setInputMode('kubeconfig')
    setDirty(false)
  }

  const onReadKubeconfigFile = (file: File | undefined) => {
    if (!file) return
    reader.current?.abort()
    const next = new FileReader()
    reader.current = next
    next.onload = () => {
      if (reader.current === next && typeof next.result === 'string') {
        form.setFieldValue('kubeconfig', next.result)
        setDirty(true)
      }
    }
    next.readAsText(file)
  }

  const busy = !!action.pending
  const error = action.failed
  const test = action.test

  return (
    <SettingsForm
      form={form}
      initialValues={initial}
      disabled={busy}
      onValuesChange={() => setDirty(true)}
      scrollToFirstError={{ focus: true }}
      onFinish={() => {
        if (!busy) save()
      }}
    >
      <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item label={K.inputMode}>
        <RadioGroup
          value={inputMode}
          onChange={(next) => setInputMode(next as 'kubeconfig' | 'manual')}
        >
          <Radio value="kubeconfig">{K.modeKubeconfig}</Radio>
          <Radio value="manual">{K.modeManual}</Radio>
        </RadioGroup>
      </Form.Item>
      {inputMode === 'kubeconfig' ? (
        <Form.Item
          name="kubeconfig"
          label={K.kubeconfigLabel}
          rules={[
            {
              required: enabled && !data.hasCredentials,
              whitespace: true,
              message: msg.common.fieldRequired(K.kubeconfigLabel),
            },
          ]}
          extra={data?.hasCredentials ? C.secretHint : undefined}
        >
          <Textarea
            className={s.clusterSecret}
            rows={6}
            spellCheck={false}
            autoComplete="off"
            placeholder={K.kubeconfigPlaceholder}
          />
        </Form.Item>
      ) : (
        <>
          <Form.Item
            name="apiServer"
            label={K.apiServer}
            rules={[
              {
                required: enabled && !cfg.apiServer,
                whitespace: true,
                message: msg.common.fieldRequired(K.apiServer),
              },
            ]}
          >
            <Input
              type="password"
              autoComplete="off"
              placeholder={cfg.apiServer ? KC.keep : undefined}
            />
          </Form.Item>
          <Form.Item
            name="bearerToken"
            label={K.bearerToken}
            dependencies={['apiServer']}
            rules={[
              {
                required: data.hasCredentials ? newServer : enabled,
                whitespace: true,
                message: newServer ? KC.changed : msg.common.fieldRequired(K.bearerToken),
              },
            ]}
            extra={data.hasCredentials && !newServer ? C.secretHint : undefined}
          >
            <Input type="password" autoComplete="new-password" />
          </Form.Item>
          <Form.Item name="caCertPem" label={K.caCert}>
            <Textarea
              className={s.clusterSecret}
              rows={3}
              spellCheck={false}
              autoComplete="off"
              placeholder={cfg.caCertPem ? KC.keep : undefined}
            />
          </Form.Item>
          <Form.Item name="allowInsecureTls" label={K.allowInsecure} valuePropName="checked">
            <Switch />
          </Form.Item>
        </>
      )}
      {inputMode === 'kubeconfig' && (
        <Form.Item>
          <FileButton onPick={onReadKubeconfigFile}>{K.uploadKubeconfig}</FileButton>
        </Form.Item>
      )}
      <Form.Item name="namespace" label={K.namespace}>
        <Input placeholder={K.namespacePlaceholder} />
      </Form.Item>
      <Form.Item name="imageRegistryHost" label={K.imageRegistryHost}>
        <Input placeholder={K.imageRegistryHostPlaceholder} />
      </Form.Item>
      <Form.Item name="rolloutTimeoutSeconds" label={K.rolloutTimeout}>
        <NumberInput min={30} max={7200} />
      </Form.Item>
      {!!error && <Notice type="error">{KC.operationFailed}</Notice>}
      {!error && !dirty && test && test.testedAt === data.lastTestedAt && (
        <Notice type={test.ok ? 'success' : 'error'}>{test.ok ? C.testPassed : KC.failed}</Notice>
      )}
      {data.configured && dirty && <Notice>{KC.testSaved}</Notice>}
      <FormActions>
        {data.source === 'environment' && (
          <Button
            variant="destructive-outline"
            loading={action.pending === 'remove'}
            onClick={async () => {
              if (
                await confirm({
                  title: K.removeTitle,
                  content: K.removeBody,
                  okText: C.remove,
                  danger: true,
                })
              )
                void action.run('remove')
            }}
          >
            {C.remove}
          </Button>
        )}
        {data.configured && data.enabled && (
          <Button
            variant="outline"
            loading={action.pending === 'test'}
            disabled={dirty}
            onClick={() => void action.run('test')}
          >
            {C.test}
          </Button>
        )}
        {dirty && (
          <Button variant="outline" onClick={reset}>
            {KC.cancel}
          </Button>
        )}
        <Button type="submit" loading={action.pending === 'save'}>
          {C.save}
        </Button>
      </FormActions>
    </SettingsForm>
  )
}

export function EnvDeliveryFilesSection({ access }: { access: FilesAccess }) {
  const client = useQueryClient()
  const [position, setPosition] = useState<Position>({ prefix: '', page: 1 })
  const parents = useRef(new Map<string, number>())
  const { prefix, page } = position
  const files = useEnvDeliveryFiles(access.id, prefix, page, access.key)
  const data =
    !files.isFetching && !files.error && files.isFetchedAfterMount && access.current()
      ? files.data
      : undefined
  const move = (next: Position) => {
    if (!access.current()) return
    if (next.prefix !== prefix) parents.current.set(prefix, page)
    setPosition({ prefix: next.prefix, page: next.page })
  }
  const refresh = () => {
    if (access.current()) void files.refetch()
  }
  const home = (path: string) =>
    path === prefix && page === 1
      ? refresh()
      : move({ prefix: path, page: path === prefix ? 1 : (parents.current.get(path) ?? 1) })
  const showResult = (view: Directory) => {
    client.setQueryData(
      [...adminKeys.envFiles(access.id, view.prefix, view.page), access.key],
      view,
    )
    move(view)
  }

  if (files.error) {
    if (isApiError(files.error) && [401, 403, 404].includes(files.error.status))
      return (
        <Notice
          type="warning"
          action={
            <Button variant="outline" onClick={access.refresh}>
              {msg.common.retry}
            </Button>
          }
        >
          {Files.denied}
        </Notice>
      )
    return <ErrorState error={new Error(Files.failed)} onRetry={refresh} />
  }
  if (!data) return <Loading />
  if (data.mode !== 'native')
    return (
      <EmptyState
        title={data.mode === 'external' ? F.externalTitle : F.unavailableMode}
        description={data.mode === 'external' ? F.externalMode(data.source) : undefined}
        action={
          <Button variant="outline" onClick={refresh}>
            {msg.common.refresh}
          </Button>
        }
      />
    )
  return (
    <ConfirmProvider key={JSON.stringify([access.key, prefix, page, files.dataUpdatedAt])}>
      <DirectoryTable
        access={access}
        view={data}
        refresh={refresh}
        updatedAt={files.dataUpdatedAt}
        move={move}
        home={home}
        showResult={showResult}
      />
    </ConfirmProvider>
  )
}

function DirectoryTable({
  access,
  view,
  updatedAt,
  refresh,
  move,
  home,
  showResult,
}: {
  access: FilesAccess
  view: Directory
  updatedAt: number
  refresh: () => void
  move: (next: Position) => void
  home: (prefix: string) => void
  showResult: (view: Directory) => void
}) {
  const { prefix, page, entries, hasMore } = view
  const write = view.canWrite && access.write
  const change = useChange(access, view, showResult)
  const columns: Column<DeliveryFileEntry>[] = [
    {
      key: 'key',
      title: F.cols.name,
      render: (_, r) =>
        r.folder ? (
          <NameLink
            icon={<Folder size={14} aria-hidden />}
            onClick={() => move({ prefix: r.key, page: 1 })}
          >
            {r.key.slice(prefix.length)}
          </NameLink>
        ) : (
          <Mono>{r.key.slice(prefix.length)}</Mono>
        ),
    },
    {
      key: 'size',
      title: F.cols.size,
      width: 112,
      align: 'right',
      render: (_, r) => (r.folder ? msg.common.empty : formatBytes(r.size)),
    },
    {
      key: 'mod',
      title: F.cols.modified,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.modified} />,
    },
    {
      key: 'sha',
      title: F.cols.sha,
      width: 120,
      render: (_, r) => (r.sha256 ? <Mono>{r.sha256.slice(0, 12)}</Mono> : msg.common.empty),
    },
    {
      key: 'ops',
      title: F.cols.actions,
      width: 176,
      render: (_, r) =>
        r.folder ? null : (
          <div className="flex flex-wrap items-center gap-2">
            <a href={deliveryFileDownloadUrl(access.id, r.key)} download>
              <Button variant="link">{F.download}</Button>
            </a>
            {write && fingerprint(r) && (
              <RowActions
                actions={[
                  { key: 'replace', label: F.replace, onClick: () => change.replace(r) },
                  { key: 'del', label: C.delete, danger: true, onClick: () => change.remove(r) },
                ]}
              />
            )}
          </div>
        ),
    },
  ]
  return (
    <>
      <DataTable<DeliveryFileEntry>
        id="admin.envFileDirectories"
        variant="bare"
        toolbar={{
          updatedAt,
          onRefresh: refresh,
          actions: write && (
            <Button disabled={change.busy} onClick={change.upload}>
              <Upload />
              {F.upload}
            </Button>
          ),
          children: (
            <div className="flex flex-wrap items-center gap-2">
              <nav aria-label={F.rootDir} className="flex flex-wrap items-center gap-1">
                {[
                  { key: '', prefix: '', name: F.rootDir },
                  ...ancestors(prefix).map((a) => ({ key: a.prefix, ...a })),
                ].map((c, i) => (
                  <Fragment key={c.key}>
                    {i > 0 && (
                      <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
                    )}
                    <Button variant="link" onClick={() => home(c.prefix)}>
                      {c.name}
                    </Button>
                  </Fragment>
                ))}
              </nav>
              <span className="text-muted-foreground">{msg.common.pageOf(page)}</span>
              {view.maxBytes ? (
                <span className="text-muted-foreground">
                  {F.maxSize(formatBytes(view.maxBytes))}
                </span>
              ) : null}
            </div>
          ),
        }}
        notice={
          <>
            {!write && <Notice>{Files.readOnly}</Notice>}
            {write && entries.some((r) => !r.folder && !fingerprint(r)) && (
              <Notice type="warning">{Files.unverified}</Notice>
            )}
          </>
        }
        rowKey={(r) => r.key}
        columns={columns}
        data={entries}
        query={{ isLoading: false, isFetching: false, error: null, refetch: refresh }}
        cursor={{
          hasPrev: page > 1,
          hasNext: hasMore,
          onPrev: () => move({ prefix, page: page - 1 }),
          onNext: () => move({ prefix, page: page + 1 }),
        }}
        empty={{ title: F.emptyTitle, description: write && page === 1 ? F.emptyDesc : undefined }}
      />
      {change.draft && (
        <ConfirmProvider>
          <FileDialog change={change} />
        </ConfirmProvider>
      )}
    </>
  )
}

function FileDialog({ change }: { change: ReturnType<typeof useChange> }) {
  const confirm = useConfirm()
  const { draft, issue, latest, busy } = change
  if (!draft) return null
  const remove = draft.kind === 'delete'
  const create = draft.kind === 'upload'
  return (
    <FormModal
      open
      width={520}
      dirty={change.dirty}
      readOnly={change.readOnly}
      danger={remove}
      title={remove ? F.deleteTitle(draft.key) : create ? F.uploadTitle : F.replaceTitle(draft.key)}
      submitText={
        remove ? C.delete : latest?.entry ? Files.overwrite : create ? F.upload : F.replace
      }
      submitting={busy}
      onClose={change.close}
      onSubmit={() => change.submit(confirm)}
    >
      <Form>
        {!remove && (
          <Form.Item label={F.fileLabel} required>
            <FileField
              aria-label={F.fileLabel}
              disabled={busy || (!!issue && issue !== 'conflict')}
              value={draft.file}
              onChange={change.choose}
            />
          </Form.Item>
        )}
        {create && (
          <Form.Item label={F.pathLabel} required>
            <Input
              aria-label={F.pathLabel}
              value={draft.key}
              disabled={busy || (!!issue && issue !== 'conflict')}
              onChange={(e) => change.setPath(e.target.value)}
              placeholder={F.pathPlaceholder}
            />
          </Form.Item>
        )}
        {issue && (
          <Notice
            type="warning"
            action={
              <Button variant="outline" size="sm" disabled={busy} onClick={change.reload}>
                {issue === 'conflict' ? Files.compare : Files.check}
              </Button>
            }
          >
            <span>{Files[issue]}</span>
          </Notice>
        )}
        {latest && (
          <DescriptionList
            columns={1}
            items={[
              { label: F.pathLabel, value: draft.key },
              { label: Files.before, value: draft.entry?.sha256 ?? msg.common.empty },
              {
                label: Files.now,
                value: latest.entry
                  ? (latest.entry.sha256 ?? Files.unverified)
                  : create
                    ? Files.absent
                    : Files.missing,
              },
            ]}
          />
        )}
        {change.error && <Notice type="error">{change.error}</Notice>}
      </Form>
    </FormModal>
  )
}
