// 产品版本（页面设计「产品版本」，列表模式）：不可变产品版本库，支持从交付对象存储引入清单第 2 版。
import { useState } from 'react'
import type { ImportRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatNumber } from '@/lib/format'
import { useListState, useCursorPager } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { useNavigate } from '@/lib/router'
import { enc } from '@/lib/request/client'
import {
  deliveryKeys,
  importPlatformVersion,
  setVersionDisabled,
  useVersionPage,
  versionSyncKeys,
  type ProductVersionListItem,
} from '../api'
import {
  RegistrationAccount,
  registrationError,
  useRegistrationCheck,
} from '../sections/RegistrationAccount'
import { VersionDeployment } from '../sections/VersionDeployment'
import { newProjectHref } from '../util'
import R from '../registrationMessages.json'
import L from '../versionDeployment.json'
import {
  Checkbox,
  type Column,
  ConfirmProvider,
  DataTable,
  Form,
  FormModal,
  Hint,
  Input,
  Mono,
  NameLink,
  Notice,
  Person,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const V = msg.delivery.versions

function hasImportDraft(values: Partial<ImportRequest>): boolean {
  return Boolean(
    values.manifestRelPath?.length ||
    values.publicKeyBase64?.length ||
    values.requireSignature ||
    values.scriptRegistration !== undefined,
  )
}

export function VersionsPage() {
  const env = useRequiredEnvId()
  const perms = usePermissions(env)
  const isAdmin = !perms.error && perms.has('system.integration:write')
  const canBind = isAdmin && perms.all('ops.script:write', 'ops.record:read')
  const canStart = !perms.error && perms.has('delivery.project:write')
  return (
    <VersionList
      key={JSON.stringify([env, isAdmin, canBind, canStart])}
      env={env}
      isAdmin={isAdmin}
      canBind={canBind}
      canStart={canStart}
    />
  )
}

function VersionList({
  env,
  isAdmin,
  canBind,
  canStart,
}: {
  env: string
  isAdmin: boolean
  canBind: boolean
  canStart: boolean
}) {
  const navigate = useNavigate()
  const start = (id: string) => navigate(newProjectHref(env, id))
  const list = useListState()
  const [importOpen, setImportOpen] = useState(false)
  const [importSession, setImportSession] = useState(0)
  const query = useVersionPage(env, list.q, list.before)
  const pager = useCursorPager(list, query.data?.nextCursor)

  const confirm = useConfirm()
  const toggle = useAction(
    (v: { id: string; disabled: boolean }) => setVersionDisabled(v.id, v.disabled),
    {
      invalidate: (_, v) => [deliveryKeys.envVersions(env), deliveryKeys.version(v.id)],
      success: (_, v) => (v.disabled ? V.disabledDone : V.enabledDone),
    },
  )

  // 1280 宽下默认的列放得下（DESIGN.md「表格」）：可升级来源、引入人默认隐藏，需要时在列设置里打开
  const cols: Column<ProductVersionListItem>[] = [
    {
      key: 'ver',
      title: V.cols.version,
      render: (_, r) => (
        <span title={r.name ? `${r.version} ${r.name}` : r.version}>
          <NameLink to={envHref(env, `delivery/versions/${enc(r.id)}`)}>
            <Mono>{r.version}</Mono>
          </NameLink>
          {r.name && (
            <>
              {' '}
              <Hint>{r.name}</Hint>
            </>
          )}
          {r.disabledAt && (
            <>
              {' '}
              <Tag>{V.disabledTag}</Tag>
            </>
          )}
        </span>
      ),
    },
    { key: 'prod', title: V.cols.product, dataIndex: 'product', width: 140 },
    {
      key: 'sig',
      title: V.cols.signature,
      width: 96,
      render: (_, r) => (
        <StatusDot tone={r.signedVerified ? 'success' : 'neutral'}>
          {r.signedVerified ? V.signed : V.unsigned}
        </StatusDot>
      ),
    },
    {
      key: 'svc',
      title: V.cols.services,
      width: 80,
      align: 'right',
      render: (_, r) => <span className="tabular-nums">{formatNumber(r.serviceCount)}</span>,
    },
    {
      key: 'deployment',
      phone: 'corner',
      title: L.title,
      width: 160,
      render: (_, row) => <VersionDeployment row={row} />,
    },
    {
      key: 'up',
      title: V.cols.upgradeFrom,
      width: 160,
      showFrom: 1360,
      render: (_, r) =>
        (r.upgradeFrom ?? []).length > 0 ? (
          <Mono>{r.upgradeFrom?.join(', ')}</Mono>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'by',
      title: V.cols.creator,
      width: 120,
      showFrom: 1160,
      render: (_, r) => <Person name={r.createdBy} />,
    },
    {
      key: 'at',
      title: V.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    ...(isAdmin || canStart
      ? [
          {
            key: 'ops',
            title: V.cols.actions,
            width: 136,
            render: (_: unknown, r: ProductVersionListItem) => (
              <RowActions
                actions={[
                  canStart &&
                    !r.disabledAt && {
                      key: 'project',
                      label: msg.delivery.list.newProject,
                      onClick: () => start(r.id),
                    },
                  isAdmin &&
                    (r.disabledAt
                      ? {
                          key: 'enable',
                          label: V.enable,
                          onClick: () => toggle.mutate({ id: r.id, disabled: false }),
                        }
                      : {
                          key: 'disable',
                          label: V.disable,
                          onClick: () =>
                            void confirm({
                              title: V.disableTitle(`${r.product} ${r.version}`),
                              content: V.disableConfirm,
                              okText: V.disable,
                              onOk: () => toggle.mutateAsync({ id: r.id, disabled: true }),
                            }),
                        }),
                ]}
              />
            ),
          } satisfies Column<ProductVersionListItem>,
        ]
      : []),
  ]

  return (
    <>
      <DataTable<ProductVersionListItem>
        id="delivery.versions"
        columns={cols}
        data={query.isError ? undefined : query.data?.items}
        cursor={pager}
        noFoot={!query.isSuccess}
        rowKey={(r) => r.id}
        query={query}
        noMatch={list.filtered && { title: V.noMatch, onClear: list.reset }}
        empty={{ title: V.empty, description: V.emptyDesc }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: V.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          create: isAdmin
            ? {
                label: V.import,
                onClick: () => {
                  if (importOpen) return
                  setImportSession((n) => n + 1)
                  setImportOpen(true)
                },
              }
            : undefined,
        }}
      />
      {isAdmin && importSession > 0 && (
        <ConfirmProvider key={importSession}>
          <ImportDialog
            open={importOpen}
            env={env}
            canBind={canBind}
            onStart={canStart ? start : undefined}
            onClose={() => setImportOpen(false)}
          />
        </ConfirmProvider>
      )}
    </>
  )
}

function ImportDialog({
  open,
  env,
  canBind,
  onStart,
  onClose,
}: {
  open: boolean
  env: string
  canBind: boolean
  /** 引入以后接着用它新建工程；没有权限不传 */
  onStart?: (id: string) => void
  onClose: () => void
}) {
  const check = useRegistrationCheck(env, 'scriptRegistration')
  const [dirty, setDirty] = useState(false)
  const [form] = Form.useForm<ImportRequest>()

  const doImport = useAction(
    async (v: ImportRequest) => {
      const binding = await check(v.scriptRegistration)
      return importPlatformVersion({
        manifestRelPath: v.manifestRelPath.trim(),
        publicKeyBase64: (v.publicKeyBase64 ?? '').trim() || undefined,
        requireSignature: !!v.requireSignature,
        ...(binding && { scriptRegistration: binding }),
      })
    },
    {
      invalidate: [deliveryKeys.envVersions(env), ...versionSyncKeys(env), [env, 'ops', 'scripts']],
      form,
      errorToast: false,
      onSuccess: (pv) => {
        onClose()
        toast[pv.notice ? 'info' : 'success']({
          content: pv.notice || R.imported,
          action: onStart && {
            label: msg.delivery.list.newProject,
            onClick: () => onStart(pv.id),
          },
        })
      },
    },
  )

  return (
    <FormModal
      open={open}
      width={800}
      title={V.importTitle}
      submitText={V.startImport}
      submitting={doImport.isPending}
      dirty={dirty}
      onClose={() => {
        if (!doImport.isPending) onClose()
      }}
      error={registrationError(doImport.error, 'scriptRegistration')}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        initialValues={{ requireSignature: false }}
        disabled={doImport.isPending}
        onValuesChange={() => {
          setDirty(hasImportDraft(form.getFieldsValue(true)))
          doImport.reset()
        }}
        onFinish={(v) => {
          if (!doImport.isPending) doImport.mutate(v)
        }}
      >
        <div className="grid grid-cols-12 gap-x-6">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item
              name="manifestRelPath"
              label={V.manifestPath}
              extra={V.manifestPathHelp}
              rules={[{ required: true, whitespace: true, message: V.manifestRequired }]}
            >
              <Input />
            </Form.Item>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Form.Item name="publicKeyBase64" label={V.publicKey} extra={V.publicKeyHelp}>
              <Input />
            </Form.Item>
          </div>
        </div>
        <Form.Item name="requireSignature" valuePropName="checked">
          <Checkbox>{V.requireSignature}</Checkbox>
        </Form.Item>
        {canBind ? (
          <RegistrationAccount env={env} field="scriptRegistration" />
        ) : (
          <Notice type="info">{R.importDefaultHelp}</Notice>
        )}
      </Form>
    </FormModal>
  )
}
