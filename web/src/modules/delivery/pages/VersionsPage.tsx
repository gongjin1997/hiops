// 产品版本（docs/design/页面设计.md 7.10，P1）：不可变产品版本库，支持从交付对象存储引入清单第 2 版。
import { useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import type { ImportRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatNumber } from '@/lib/format'
import { useListState } from '@/lib/list'
import { labelOf } from '@/lib/status'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  deliveryKeys,
  importPlatformVersion,
  setVersionDisabled,
  useEnvVersions,
  type ProductVersionListItem,
} from '../api'
import {
  RegistrationAccount,
  registrationError,
  useRegistrationCheck,
} from '../sections/RegistrationAccount'
import { VersionDeployment } from '../sections/VersionDeployment'
import R from '../registrationMessages.json'
import L from '../versionDeployment.json'
import {
  Button,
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
  RadioGroup,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const V = msg.delivery.versions

function versionServiceCount({
  serviceCount,
  services,
}: ProductVersionListItem): number | undefined {
  if (serviceCount !== undefined) {
    return Number.isSafeInteger(serviceCount) && serviceCount >= 0 ? serviceCount : undefined
  }
  // 旧版只有实际返回服务清单时才能计数。同一版本的服务名唯一。
  if (!Array.isArray(services)) return undefined
  const names = new Set<string>()
  for (const service of services) {
    if (typeof service?.name !== 'string' || !service.name.trim() || names.has(service.name))
      return undefined
    names.add(service.name)
  }
  return services.length
}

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
  return (
    <VersionList
      key={JSON.stringify([env, isAdmin, canBind])}
      env={env}
      isAdmin={isAdmin}
      canBind={canBind}
    />
  )
}

function VersionList({
  env,
  isAdmin,
  canBind,
}: {
  env: string
  isAdmin: boolean
  canBind: boolean
}) {
  const list = useListState()
  const [importOpen, setImportOpen] = useState(false)
  const [importSession, setImportSession] = useState(0)
  const query = useEnvVersions(env)

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase()
    return query.data?.filter(
      (r) =>
        !kw ||
        r.version.toLowerCase().includes(kw) ||
        r.product.toLowerCase().includes(kw) ||
        (r.name ?? '').toLowerCase().includes(kw),
    )
  }, [query.data, list.q])

  const confirm = useConfirm()
  const toggle = useAction(
    (v: { id: string; disabled: boolean }) => setVersionDisabled(v.id, v.disabled),
    {
      invalidate: (_, v) => [deliveryKeys.envVersions(env), deliveryKeys.version(v.id)],
      success: (_, v) => (v.disabled ? V.disabledDone : V.enabledDone),
    },
  )

  // 1280 宽下默认的列放得下（DESIGN.md 5.6）：可升级来源、引入人默认隐藏，需要时在列设置里打开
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
      render: (_, r) => (
        <span className="tabular-nums">{formatNumber(versionServiceCount(r))}</span>
      ),
    },
    {
      key: 'deployment',
      title: L.title,
      width: 160,
      render: (_, row) => (
        <VersionDeployment env={env} row={row} total={versionServiceCount(row)} />
      ),
    },
    {
      key: 'up',
      title: V.cols.upgradeFrom,
      width: 160,
      defaultHidden: true,
      render: (_, r) =>
        (r.upgradeFrom ?? []).length > 0 ? (
          <Mono>{r.upgradeFrom?.join(', ')}</Mono>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'scope',
      title: V.cols.scope,
      width: 104,
      // 管理员多一列“操作”，来源默认收进列设置，1280 宽（内容区 1028）下放得下
      defaultHidden: isAdmin,
      render: (_, r) => <Tag>{labelOf(V.scope, r.scope, 'delivery.versionScope')}</Tag>,
    },
    {
      key: 'by',
      title: V.cols.creator,
      width: 120,
      defaultHidden: true,
      render: (_, r) => <Person name={r.createdBy} />,
    },
    {
      key: 'at',
      title: V.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    ...(isAdmin
      ? [
          {
            key: 'ops',
            title: V.cols.actions,
            width: 88,
            render: (_: unknown, r: ProductVersionListItem) => (
              <RowActions
                actions={[
                  r.disabledAt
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
                            title: V.disable,
                            content: V.disableConfirm,
                            okText: V.disable,
                            onOk: () => toggle.mutateAsync({ id: r.id, disabled: true }),
                          }),
                      },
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
        data={query.isError ? undefined : rows}
        noFoot={!query.isSuccess}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: V.noMatch } : { title: V.empty, description: V.emptyDesc }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: V.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: isAdmin ? (
            <Button
              onClick={() => {
                if (importOpen) return
                setImportSession((n) => n + 1)
                setImportOpen(true)
              }}
            >
              <Plus />
              {V.import}
            </Button>
          ) : undefined,
        }}
      />
      {isAdmin && importSession > 0 && (
        <ConfirmProvider key={importSession}>
          <ImportDialog
            open={importOpen}
            env={env}
            canBind={canBind}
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
  onClose,
}: {
  open: boolean
  env: string
  canBind: boolean
  onClose: () => void
}) {
  const check = useRegistrationCheck(env, 'scriptRegistration')
  const [source, setSource] = useState<'store' | 'upload'>('store')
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
      invalidate: [
        deliveryKeys.envVersions(env),
        [env, 'apps', 'templates'],
        [env, 'apps', 'step-types'],
        [env, 'ops', 'scripts'],
      ],
      form,
      errorToast: false,
      success: (pv) => (pv.notice ? '' : R.imported),
      onSuccess: (pv) => {
        onClose()
        if (pv?.notice) {
          toast.info(pv.notice)
        }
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
      readOnly={source === 'upload'}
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
          if (source === 'store' && !doImport.isPending) doImport.mutate(v)
        }}
      >
        <Form.Item label={V.importSource}>
          <RadioGroup
            value={source}
            onChange={(next) => setSource(next as 'store' | 'upload')}
            options={[
              { value: 'store', label: V.importFromStore },
              { value: 'upload', label: V.importUpload },
            ]}
          />
        </Form.Item>
        {source === 'upload' ? (
          <Notice type="info">{V.importUploadUnavailable}</Notice>
        ) : (
          <>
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
          </>
        )}
      </Form>
    </FormModal>
  )
}
