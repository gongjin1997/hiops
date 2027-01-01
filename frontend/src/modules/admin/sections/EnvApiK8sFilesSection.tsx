// 环境详情 · 接口调用规则、容器集群与交付文件分区（页面设计「环境管理」、D1、R1、R2）。
import { Fragment, useEffect, useRef, useState } from 'react'
import { ChevronRight, File as FileIcon, Folder, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import type {
  APICallRule,
  APICallRuleInput,
  DeliveryFileEntry,
  DeliveryFilePage,
} from '@/api/schema'
import type { useClusterSummary } from '@/lib/env/manifestCluster'
import type { useClusterQuery } from '@/domain/Cluster/access'
import { denied, useClusterAction } from '@/domain/Cluster/action'
import { ClusterForm } from '@/domain/Cluster/ClusterForm'
import KC from '@/domain/Cluster/messages.json'
import { saveUrl } from '@/lib/download'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf, statusOf } from '@/lib/status'
import {
  adminApi,
  adminKeys,
  deliveryFileDownloadUrl,
  useEnvApiCallRules,
  useEnvDeliveryFiles,
} from '../api'
import { formatBytes } from '@/lib/format'
import s from '../admin.module.css'

import { useQueryClient } from '@tanstack/react-query'
import { isApiError } from '@/lib/request/errors'
import type { SettingsAccess } from '@/lib/env/settingsAccess'
import { ancestors, type Position } from '../deliveryFiles/model'
import { useChange } from '../deliveryFiles/useChange'
import Transfer from '@/lib/transfer/messages.json'
import Files from '../deliveryFiles/messages.json'
import {
  Button,
  type Column,
  CopyText,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  ErrorState,
  FileField,
  ForbiddenState,
  Form,
  FormDrawer,
  useDraftChanges,
  FormModal,
  Input,
  Loading,
  Mono,
  NameLink,
  Notice,
  PasswordInput,
  RowActions,
  SectionTitle,
  Select,
  StatusDot,
  Time,
  TIME_WIDTH,
  useConfirm,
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
      render: (_, r) => labelOf(A.authTypes, r.authType, 'admin.authType'),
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
          create: canWrite && {
            label: A.add,
            onClick: () => setDrawer({ open: true, editing: null }),
          },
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
  authType: NonNullable<APICallRuleInput['authType']>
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
      submitText={editing ? C.save : C.create}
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

type ClusterQuery = ReturnType<typeof useClusterSummary>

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
  access: SettingsAccess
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
  if (action.conflict || action.uncertain)
    return (
      <ErrorState
        error={null}
        title={action.conflict ? KC.exists : KC.unconfirmed}
        onRetry={action.retry}
      />
    )
  if (!status || !data || query.error) return <ErrorState error={null} onRetry={action.retry} />
  const canWrite = access.write

  return (
    <div className={s.section}>
      <SectionTitle
        hint={K.desc}
        topic="target"
        extra={<StatusDot tone={status.tone}>{status.label}</StatusDot>}
      >
        {K.title}
      </SectionTitle>
      {data.source === 'environment' ? (
        <DescriptionList
          columns={2}
          items={[
            { label: KC.credential, value: data.hasCredentials ? C.configured : C.unconfigured },
            { label: C.updatedAt, value: <Time value={data.updatedAt} /> },
            { label: C.lastTestedAt, value: <Time value={data.lastTestedAt} /> },
            // 通过时标题右边已经写了，这里只写没通过的
            data.lastTestStatus === 'failed' && { label: C.lastTestMessage, value: KC.failed },
          ]}
        />
      ) : (
        !canWrite && <Notice>{KC.missing}</Notice>
      )}
      {canWrite && (
        <ClusterForm key={`${data.source}:${data.updatedAt}`} data={data} action={action} />
      )}
    </div>
  )
}

export function EnvDeliveryFilesSection({ access }: { access: SettingsAccess }) {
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
  const showResult = (view: DeliveryFilePage) => {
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
  if (!data)
    return (
      <div className={s.section}>
        <Loading />
      </div>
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
  access: SettingsAccess
  view: DeliveryFilePage
  updatedAt: number
  refresh: () => void
  move: (next: Position) => void
  home: (prefix: string) => void
  showResult: (view: DeliveryFilePage) => void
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
          <span className="flex min-w-0 items-center gap-2">
            <FileIcon size={14} aria-hidden className="shrink-0 text-muted-foreground" />
            <Mono>{r.key.slice(prefix.length)}</Mono>
          </span>
        ),
    },
    {
      key: 'size',
      title: F.cols.size,
      width: 96,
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
      width: 148,
      showFrom: 860,
      render: (_, r) => (r.sha256 ? <CopyText value={r.sha256} /> : msg.common.empty),
    },
    {
      key: 'ops',
      title: F.cols.actions,
      width: 148,
      render: (_, r) =>
        r.folder ? null : (
          <RowActions
            actions={[
              {
                key: 'download',
                label: F.download,
                onClick: () => saveUrl(deliveryFileDownloadUrl(access.id, r.key)),
              },
              write && { key: 'replace', label: F.replace, onClick: () => change.replace(r) },
              write && {
                key: 'del',
                label: C.delete,
                danger: true,
                onClick: () => change.remove(r),
              },
            ]}
          />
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
              {(page > 1 || hasMore) && (
                <span className="text-muted-foreground">{msg.common.pageOf(page)}</span>
              )}
            </div>
          ),
        }}
        notice={!write && <Notice>{Files.readOnly}</Notice>}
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
      title={remove ? F.deleteTitle(draft.key) : create ? F.upload : F.replaceTitle(draft.key)}
      submitText={
        remove ? C.delete : latest?.entry ? Files.overwrite : create ? msg.common.upload : F.replace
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
        {!remove &&
          (change.progress ? (
            <div className="flex items-center gap-2">
              <span role="status" className="tabular-nums">
                {Transfer[change.progress.phase]} {change.progress.percent}%
              </span>
              <Button size="sm" variant="outline" onClick={change.pause}>
                {Transfer.cancel}
              </Button>
            </div>
          ) : (
            <span className="text-13 text-muted-foreground">{Transfer.resume}</span>
          ))}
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
                value: latest.entry ? latest.entry.sha256 : create ? Files.absent : Files.missing,
              },
            ]}
          />
        )}
        {change.error && <Notice type="error">{change.error}</Notice>}
      </Form>
    </FormModal>
  )
}
