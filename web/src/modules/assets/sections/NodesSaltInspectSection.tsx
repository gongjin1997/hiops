// 执行节点的两个子页（docs/design/页面设计.md 7.15，D54）：Salt 通道（P3：左栏摘要和分区导航，右栏主控、Minion 归属、受管文件）
// 与巡检（统计卡一行 + 结果卡片，登记概况在抽屉里）。不分页签，卡片里不再套卡片。
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from '@/lib/router'

import { Download, Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { hexSizeFor, type HexItem } from '@/domain/Hex/HexGrid'
import { authKeys, useMe, useNavigation, type Navigation } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { errorText, useAction } from '@/lib/query/action'
import { statusOf } from '@/lib/status'
import {
  assetKeys,
  createSaltMaster,
  deleteSaltBinding,
  deleteSaltFile,
  deleteSaltMaster,
  saveSaltBinding,
  saveSaltFile,
  useHosts,
  useSaltBindings,
  useSaltFiles,
  useSaltMasters,
  type InspectReport,
  type SaltBinding,
  type SaltFileRule,
  type SaltMaster,
} from '../api'
import { downloadCsv, isValidIpAddress, isValidSaltFilePath, isValidSha256 } from '../util'
import {
  canInspect,
  canInspectHosts,
  hasNodeAccess,
  masterLimit,
  nodeLimit,
  useInspection,
} from './inspection'
import I from './inspection.json'
import { MasterActions, type MasterAction } from '../salt/MasterActions'
import { SaltAccess } from '../salt/access'
import { ReplyDrawer, useFileActions } from '../salt/Operations'
import MESSAGES from '../salt/messages.json'
import { HostInspection } from '../inspection/HostInspection'
import H from '../inspection/messages.json'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  EmptyState,
  ForbiddenState,
  Form,
  FormDrawer,
  Hint,
  Input,
  Mono,
  Notice,
  ObjectSummary,
  PageLoading,
  Panel,
  PasswordInput,
  RowActions,
  SectionNav,
  SectionTitle,
  Segmented,
  Select,
  SplitPanel,
  Status,
  StatusDot,
  Switch,
  Time,
  TIME_WIDTH,
  Tooltip,
  useConfirm,
} from '@/kit'

const N = msg.assets.nodes
const S = N.salt
const INS = N.inspection

export const SALT_SECTIONS = ['masters', 'bindings', 'files'] as const
export type SaltSection = (typeof SALT_SECTIONS)[number]

function inspectNodeStatus(status: string) {
  const known = Object.hasOwn(INS.status, status)
  return {
    tone: statusOf('agent', known ? status : undefined).tone,
    label: known ? INS.status[status]! : I.unknown,
  }
}

// 权限可能在表单校验或二次确认期间变化。提交时再查当前环境的权限，离开页面后不执行旧操作。
function useSaltWrite(env: string) {
  const nav = useNavigation(env)
  const client = useQueryClient()
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  const canWrite = hasNodeAccess(nav.data, env, 'node.salt:write')
  const allowed = (...extra: string[]) => {
    const current = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      mounted.current &&
      current?.status === 'success' &&
      hasNodeAccess(current.data, env, 'node.salt:write', ...extra)
    )
  }
  return {
    canWrite,
    allowed,
    canInspect: canInspectHosts(nav.data, env),
    canReadHosts: hasNodeAccess(nav.data, env, 'cmdb.asset:read'),
  }
}

/** Salt 通道子页：分区写进地址 nodes/salt/{masters|bindings|files}，左栏分区后面是条数。 */
export function NodesSaltSection({ env, section }: { env: string; section: SaltSection }) {
  const nav = useNavigation(env)
  const canRead = !nav.error && hasNodeAccess(nav.data, env)
  const masters = useSaltMasters(env, canRead)
  const bindings = useSaltBindings(env, canRead)
  const files = useSaltFiles(env, canRead)
  const base = envHref(env, 'assets/nodes/salt')
  const scope = JSON.stringify([
    env,
    hasNodeAccess(nav.data, env, 'node.salt:write'),
    hasNodeAccess(nav.data, env, 'cmdb.asset:read'),
    canInspectHosts(nav.data, env),
  ])
  usePageCrumbs([{ label: N.pages.salt, to: `${base}/masters` }, { label: S.sections[section] }])
  if (nav.isLoading) return <PageLoading />
  if (!canRead)
    return (
      <Panel>
        <ForbiddenState />
      </Panel>
    )
  const counts: Record<SaltSection, number | undefined> = {
    masters: masters.data?.length,
    bindings: bindings.data?.length,
    files: files.data?.length,
  }
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary name={N.pages.salt} meta={<Hint>{N.saltIntro}</Hint>} />
          <SectionNav
            label={N.pages.salt}
            active={section}
            groups={[
              {
                items: SALT_SECTIONS.map((k) => ({
                  key: k,
                  label: S.sections[k],
                  to: `${base}/${k}`,
                  count: counts[k],
                })),
              },
            ]}
          />
        </>
      }
    >
      {section === 'masters' && <SaltMastersTab key={scope} env={env} />}
      {section === 'bindings' && <SaltBindingsTab key={scope} env={env} />}
      {section === 'files' && <SaltFilesTab key={scope} env={env} />}
    </SplitPanel>
  )
}

function SaltMastersTab({ env }: { env: string }) {
  const M = S.masters
  const [action, choose] = useState<MasterAction>()
  const confirm = useConfirm()
  const { canWrite, allowed } = useSaltWrite(env)
  const masters = useSaltMasters(env)
  const [open, setOpen] = useState(false)
  const [form] = Form.useForm<{
    endpoint: string
    address: string
    username: string
    password: string
  }>()

  useEffect(() => {
    if (!canWrite && open) {
      form.resetFields()
      setOpen(false)
    }
  }, [canWrite, form, open])

  const add = useAction(
    (v: { endpoint: string; address: string; username: string; password: string }) =>
      createSaltMaster(env, v),
    {
      invalidate: [assetKeys.saltMasters(env)],
      success: M.added,
      form,
      errorToast: false,
      onSuccess: () => {
        form.resetFields()
        setOpen(false)
      },
    },
  )

  const del = useAction((id: number) => deleteSaltMaster(env, id), {
    invalidate: [
      assetKeys.saltMasters(env),
      assetKeys.saltBindings(env),
      assetKeys.saltFiles(env),
      assetKeys.hosts(env),
    ],
    success: M.removed,
  })

  // 1280 宽时右栏约 730：账号默认收起
  const cols: Column<SaltMaster>[] = [
    {
      key: 'ep',
      title: M.cols.endpoint,
      ellipsis: true,
      render: (_, r) => <Mono>{r.endpoint}</Mono>,
    },
    { key: 'addr', title: M.cols.address, width: 120, render: (_, r) => <Mono>{r.address}</Mono> },
    {
      key: 'user',
      title: M.cols.user,
      width: 120,
      defaultHidden: true,
      render: (_, r) => r.username,
    },
    {
      key: 'st',
      title: M.cols.status,
      width: 96,
      render: (_, r) => <Status domain="saltMaster" value={r.running || r.status} />,
    },
    {
      key: 'upd',
      title: M.cols.updated,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: M.cols.actions,
      width: 160,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: MESSAGES.edit, onClick: () => choose({ item: r, mode: 'edit' }) },
            { key: 'scan', label: MESSAGES.scan, onClick: () => choose({ item: r, mode: 'scan' }) },
            {
              key: 'del',
              label: M.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: M.removeTitle(r.endpoint),
                  content: M.removeBody,
                  okText: M.remove,
                  danger: true,
                  onOk: async () => {
                    if (allowed()) await del.mutateAsync(r.id)
                  },
                }),
            },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<SaltMaster>
        id="assets.saltMasters"
        variant="bare"
        toolbar={{
          updatedAt: masters.dataUpdatedAt || undefined,
          onRefresh: () => void masters.refetch(),
          refreshing: masters.isFetching,
          actions: canWrite && (
            <Button onClick={() => setOpen(true)}>
              <Plus aria-hidden />
              {M.add}
            </Button>
          ),
        }}
        rowKey={(r) => String(r.id)}
        columns={canWrite ? cols : cols.filter((c) => c.key !== 'ops')}
        data={masters.data ?? []}
        query={masters}
        empty={{ title: M.empty, description: M.emptyDesc }}
      />
      {action && canWrite && (
        <SaltAccess env={env} need="manage">
          {(access) => (
            <MasterActions action={action} access={access} close={() => choose(undefined)} />
          )}
        </SaltAccess>
      )}
      <FormDrawer
        open={open && canWrite}
        size={480}
        title={M.addTitle}
        submitText={M.add}
        submitting={add.isPending}
        onClose={() => setOpen(false)}
        onSubmit={() => form.submit()}
      >
        <Form
          form={form}
          onFinish={(v) => {
            if (allowed()) add.mutate(v)
          }}
        >
          {!!add.error && <Notice type="error">{errorText(add.error)}</Notice>}
          <Form.Item
            name="endpoint"
            label={M.endpoint}
            extra={M.endpointHelp}
            rules={[{ required: true }]}
          >
            <Input />
          </Form.Item>
          <Form.Item
            name="address"
            label={M.address}
            rules={[
              {
                required: true,
                validator: (_, v: string) =>
                  isValidIpAddress(v ?? '')
                    ? Promise.resolve()
                    : Promise.reject(new Error(msg.assets.hosts.form.invalidIp)),
              },
            ]}
          >
            <Input />
          </Form.Item>
          <Form.Item name="username" label={M.username} rules={[{ required: true }]}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name="password"
            label={M.password}
            extra={M.passwordHelp}
            rules={[{ required: true }]}
          >
            <PasswordInput autoComplete="new-password" />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  )
}

function SaltBindingsTab({ env }: { env: string }) {
  const B = S.bindings
  const confirm = useConfirm()
  const { canWrite, allowed, canReadHosts, canInspect: inspect } = useSaltWrite(env)
  const canBind = canWrite && canReadHosts
  const [reply, showReply] = useState(false)
  const bindings = useSaltBindings(env)
  const masters = useSaltMasters(env)
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState<SaltBinding | null>(null)
  const hosts = useHosts(env, canBind && open)
  const [form] = Form.useForm<{ assetId: string; masterId: number; minionId: string }>()

  useEffect(() => {
    if (!canBind && open) {
      setOpen(false)
      setEditing(null)
    }
  }, [canBind, open])

  useEffect(() => {
    if (!open) return
    form.setFieldsValue(
      editing
        ? { assetId: editing.assetId, masterId: editing.masterId, minionId: editing.minionId }
        : { assetId: '', masterId: masters.data?.[0]?.id, minionId: '' },
    )
  }, [open, editing, form, masters.data])

  const save = useAction(
    (v: { assetId: string; masterId: number; minionId: string }) => {
      const host = (hosts.data ?? []).find((h) => h.id === v.assetId)
      return saveSaltBinding(env, {
        assetId: v.assetId,
        hostName: host?.hostName ?? editing?.hostName ?? v.assetId,
        hostIp: host?.address ?? editing?.hostIp ?? '',
        masterId: v.masterId,
        minionId: v.minionId.trim(),
      })
    },
    {
      invalidate: [assetKeys.saltBindings(env), assetKeys.saltFiles(env), assetKeys.hosts(env)],
      success: B.saved,
      form,
      errorToast: false,
      onSuccess: () => {
        setOpen(false)
        setEditing(null)
      },
    },
  )

  const del = useAction((assetId: string) => deleteSaltBinding(env, assetId), {
    invalidate: [assetKeys.saltBindings(env), assetKeys.saltFiles(env), assetKeys.hosts(env)],
    success: B.removed,
  })

  // 主机名和 IP 总是一起看，合成一列；更新时间默认收起（1280 宽时右栏约 730）
  const cols: Column<SaltBinding>[] = [
    {
      key: 'host',
      title: B.cols.host,
      ellipsis: true,
      render: (_, r) => (
        <span title={`${r.hostName} ${r.hostIp}`}>
          <span className="font-semibold">{r.hostName}</span>{' '}
          <Hint>
            <Mono>{r.hostIp}</Mono>
          </Hint>
        </span>
      ),
    },
    {
      key: 'master',
      title: B.cols.master,
      width: 132,
      render: (_, r) => <Mono>{r.masterIp}</Mono>,
    },
    {
      key: 'minion',
      title: B.cols.minion,
      width: 160,
      ellipsis: true,
      render: (_, r) => <Mono>{r.minionId}</Mono>,
    },
    {
      key: 'upd',
      title: B.cols.updated,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: B.cols.actions,
      width: 120,
      render: (_, r) => (
        <RowActions
          actions={[
            canBind && {
              key: 'edit',
              label: B.edit,
              onClick: () => {
                setEditing(r)
                setOpen(true)
              },
            },
            {
              key: 'del',
              label: B.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: B.removeTitle(r.hostName),
                  content: B.removeBody,
                  okText: B.remove,
                  danger: true,
                  onOk: async () => {
                    if (allowed()) await del.mutateAsync(r.assetId)
                  },
                }),
            },
          ]}
        />
      ),
    },
  ]
  const noMasters = (masters.data?.length ?? 0) === 0

  return (
    <>
      <DataTable<SaltBinding>
        id="assets.saltBindings"
        variant="bare"
        toolbar={{
          updatedAt: bindings.dataUpdatedAt || undefined,
          onRefresh: () => void bindings.refetch(),
          refreshing: bindings.isFetching,
          actions: (
            <div className="flex gap-2">
              {inspect && (
                <Button
                  variant="outline"
                  disabled={!bindings.data?.length || !!bindings.error}
                  onClick={() => showReply(true)}
                >
                  {MESSAGES.reply}
                </Button>
              )}
              {canBind && (
                <Tooltip content={noMasters ? B.noMasters : undefined}>
                  <Button
                    disabled={noMasters}
                    onClick={() => {
                      setEditing(null)
                      setOpen(true)
                    }}
                  >
                    <Plus aria-hidden />
                    {B.add}
                  </Button>
                </Tooltip>
              )}
            </div>
          ),
        }}
        rowKey={(r) => r.assetId}
        columns={canWrite ? cols : cols.filter((c) => c.key !== 'ops')}
        data={bindings.data ?? []}
        query={bindings}
        empty={{ title: B.empty, description: B.emptyDesc }}
      />
      {reply && inspect && (
        <ReplyDrawer
          env={env}
          bindings={bindings.error ? [] : (bindings.data ?? [])}
          close={() => showReply(false)}
        />
      )}
      <FormDrawer
        open={open && canBind}
        size={480}
        title={editing ? B.editTitle : B.addTitle}
        submitText={msg.common.save}
        submitting={save.isPending}
        onClose={() => {
          setOpen(false)
          setEditing(null)
        }}
        onSubmit={() => form.submit()}
      >
        <Form
          form={form}
          onFinish={(v) => {
            if (allowed('cmdb.asset:read')) save.mutate(v)
          }}
        >
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="assetId" label={B.host} rules={[{ required: true }]}>
            <Select
              searchable
              disabled={!!editing}
              options={(hosts.data ?? [])
                .filter(
                  (h) =>
                    h.lifecycleStatus !== 'retired' &&
                    !h.retiredAt &&
                    !h.goNodeId &&
                    h.channelType !== 'agent',
                )
                .map((h) => ({ value: h.id, label: `${h.hostName} (${h.address})` }))}
            />
          </Form.Item>
          <Form.Item name="masterId" label={B.master} rules={[{ required: true }]}>
            <Select
              options={(masters.data ?? []).map((m) => ({
                value: m.id,
                label: `${m.endpoint} (${m.address})`,
              }))}
            />
          </Form.Item>
          <Form.Item
            name="minionId"
            label={B.minion}
            extra={B.minionHelp}
            rules={[
              { required: true },
              { pattern: /^[A-Za-z0-9._-]{1,128}$/, message: I.invalidMinion },
            ]}
          >
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  )
}

function SaltFilesTab({ env }: { env: string }) {
  const F = S.files
  const confirm = useConfirm()
  const { canWrite, allowed, canReadHosts, canInspect: inspect } = useSaltWrite(env)
  const files = useSaltFiles(env)
  const bindings = useSaltBindings(env)
  const [open, setOpen] = useState(false)
  const [form] = Form.useForm<{
    assetId: string
    source: string
    destination: string
    sha256: string
  }>()

  useEffect(() => {
    if (!canWrite && open) {
      form.resetFields()
      setOpen(false)
    }
  }, [canWrite, form, open])

  const manage = canWrite && canReadHosts
  const actions = useFileActions(
    env,
    files.error ? [] : (files.data ?? []),
    bindings.error ? [] : (bindings.data ?? []),
    manage,
    inspect,
  )
  const hostByAsset = new Map((bindings.data ?? []).map((b) => [b.assetId, b.hostName]))

  const save = useAction(
    (v: { assetId: string; source: string; destination: string; sha256: string }) =>
      saveSaltFile(env, {
        assetId: v.assetId,
        source: v.source.trim(),
        destination: v.destination.trim(),
        sha256: v.sha256.trim().toLowerCase(),
      }),
    {
      invalidate: [assetKeys.saltFiles(env)],
      success: F.saved,
      form,
      errorToast: false,
      onSuccess: () => {
        form.resetFields()
        setOpen(false)
      },
    },
  )

  const del = useAction((r: SaltFileRule) => deleteSaltFile(env, r.assetId, r.ruleVersion), {
    invalidate: [assetKeys.saltFiles(env)],
    success: F.removed,
  })

  // 规则版本默认收起（1280 宽时右栏约 730）；路径单行省略，悬停看全文
  const cols: Column<SaltFileRule>[] = [
    {
      key: 'host',
      title: F.cols.host,
      width: 116,
      ellipsis: true,
      render: (_, r) => {
        const hostName = hostByAsset.get(r.assetId)
        return (
          <span className="font-semibold" title={hostName ? undefined : r.assetId}>
            {hostName ?? I.unmatchedHost}
          </span>
        )
      },
    },
    {
      key: 'src',
      title: F.cols.source,
      ellipsis: true,
      render: (_, r) => (
        <span title={r.source}>
          <Mono>{r.source}</Mono>
        </span>
      ),
    },
    {
      key: 'dst',
      title: F.cols.destination,
      ellipsis: true,
      render: (_, r) => (
        <span title={r.destination}>
          <Mono>{r.destination}</Mono>
        </span>
      ),
    },
    {
      key: 'sha',
      title: F.cols.sha256,
      width: 114,
      defaultHidden: true,
      render: (_, r) => (
        <span title={r.sha256}>
          <Mono>{r.sha256.slice(0, 12)}</Mono>
        </span>
      ),
    },
    {
      key: 'ver',
      title: F.cols.version,
      width: 100,
      defaultHidden: true,
      render: (_, r) => r.ruleVersion,
    },
    {
      key: 'ops',
      title: F.cols.actions,
      width: manage && inspect ? 232 : inspect || manage ? 140 : 80,
      render: (_, r) => (
        <RowActions
          actions={[
            manage && {
              key: 'dispatch',
              label: MESSAGES.dispatch,
              onClick: () => actions.dispatch(r),
            },
            inspect && { key: 'check', label: MESSAGES.check, onClick: () => actions.check(r) },
            canWrite && {
              key: 'del',
              label: F.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: F.removeTitle(r.destination),
                  content: F.removeBody,
                  okText: F.remove,
                  danger: true,
                  onOk: async () => {
                    if (allowed()) await del.mutateAsync(r)
                  },
                }),
            },
          ]}
        />
      ),
    },
  ]
  const noBindings = (bindings.data?.length ?? 0) === 0

  return (
    <>
      <DataTable<SaltFileRule>
        id="assets.saltFiles"
        variant="bare"
        toolbar={{
          updatedAt: files.dataUpdatedAt || undefined,
          onRefresh: () => void files.refetch(),
          refreshing: files.isFetching,
          actions: (
            <div className="flex gap-2">
              {actions.lookup}
              {canWrite && (
                <Tooltip content={noBindings ? S.bindings.empty : undefined}>
                  <Button disabled={noBindings} onClick={() => setOpen(true)}>
                    <Plus aria-hidden />
                    {F.add}
                  </Button>
                </Tooltip>
              )}
            </div>
          ),
        }}
        rowKey={(r) => `${r.assetId}:${r.ruleVersion}`}
        columns={canWrite || inspect ? cols : cols.filter((c) => c.key !== 'ops')}
        data={files.error ? [] : (files.data ?? [])}
        query={files}
        empty={{ title: F.empty, description: F.hostHelp }}
      />
      {actions.panels}
      <FormDrawer
        open={open && canWrite}
        size={480}
        title={F.addTitle}
        submitText={msg.common.save}
        submitting={save.isPending}
        onClose={() => setOpen(false)}
        onSubmit={() => form.submit()}
      >
        <Form
          form={form}
          onFinish={(v) => {
            if (allowed()) save.mutate(v)
          }}
        >
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="assetId" label={F.host} extra={F.hostHelp} rules={[{ required: true }]}>
            <Select
              searchable
              options={(bindings.data ?? []).map((b) => ({
                value: b.assetId,
                label: `${b.hostName} (${b.minionId})`,
              }))}
            />
          </Form.Item>
          <Form.Item
            name="source"
            label={F.source}
            rules={[
              {
                required: true,
                validator: (_, v: string) =>
                  isValidSaltFilePath(v ?? '', 'salt://file/')
                    ? Promise.resolve()
                    : Promise.reject(new Error(I.invalidSource)),
              },
            ]}
          >
            <Input placeholder="salt://file/" />
          </Form.Item>
          <Form.Item
            name="destination"
            label={F.destination}
            extra={F.pathHelp}
            rules={[
              {
                required: true,
                validator: (_, v: string) =>
                  isValidSaltFilePath(v ?? '', '/opt/hiops/files/')
                    ? Promise.resolve()
                    : Promise.reject(new Error(I.invalidManagedPath)),
              },
            ]}
          >
            <Input placeholder="/opt/hiops/files/" />
          </Form.Item>
          <Form.Item
            name="sha256"
            label={F.sha256}
            extra={F.sha256Help}
            rules={[
              {
                required: true,
                validator: (_, v: string) =>
                  isValidSha256(v ?? '')
                    ? Promise.resolve()
                    : Promise.reject(new Error(F.invalidSha)),
              },
            ]}
          >
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  )
}

// 视图和淡化状态可分享。选择和详情只引用当前结果中的真实标识。
export function useNodeView(ids: string[], pageSize?: number) {
  const [params, setParams] = useSearchParams()
  const [marked, setMarked] = useState<Set<string>>(new Set())
  const [detail, open] = useState('')
  const active = new Set(ids)
  const selected = new Set([...marked].filter((id) => active.has(id)))
  const hidden = (params.get('hide') ?? '').split(',').filter(Boolean)
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(params)
    if (key === 'view' && !value && pageSize && selected.size) {
      const page = Math.floor(ids.findIndex((id) => selected.has(id)) / pageSize) + 1
      if (page > 1) next.set('page', String(page))
      else next.delete('page')
    }
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }
  const available = ids.length >= 20
  const hex = available && params.get('view') === 'hex'
  const toggle = (state: string) =>
    set(
      'hide',
      (hidden.includes(state) ? hidden.filter((s) => s !== state) : [...hidden, state]).join(','),
    )
  const switcher = available && (
    <Segmented
      size="sm"
      value={hex ? 'hex' : 'table'}
      onChange={(value) => set('view', value === 'hex' ? 'hex' : '')}
      options={[
        { value: 'table', label: msg.assets.hosts.viewTable },
        { value: 'hex', label: msg.assets.hosts.viewHex },
      ]}
    />
  )
  const summary = (
    <div className="flex flex-wrap items-center gap-2">
      <span>{msg.common.totalOf(String(ids.length), msg.assets.nodes.agents.unit)}</span>
      {!!selected.size && (
        <>
          <span role="status">
            {msg.common.selected(String(selected.size), msg.assets.nodes.agents.unit)}
          </span>
          <Button variant="outline" size="sm" onClick={() => setMarked(new Set())}>
            {msg.common.clearSelection}
          </Button>
        </>
      )}
    </div>
  )
  const selection = {
    selected: [...selected],
    actions: [],
    unit: msg.assets.nodes.agents.unit,
    onChange: (keys: React.Key[]) => setMarked(new Set(keys.map(String))),
  }
  const grid = {
    hidden,
    selected,
    onSelect: setMarked,
    onOpen: (item: HexItem) => open(item.id),
    unit: msg.assets.nodes.agents.unit,
    hint: msg.common.hexHint,
    size: hexSizeFor(ids.length),
  }
  return { hex, switcher, summary, selection, grid, detail, open, toggle }
}

/** 巡检子页：按主机巡检的结果（统计卡一行 + 结果卡片，D54）；登记概况在抽屉里。 */
export function NodesInspectionSection({ env }: { env: string }) {
  usePageCrumbs([{ label: N.pages.inspection }])
  const nav = useNavigation(env)
  const me = useMe()
  const user = me.data?.user
  if (nav.isLoading || nav.isFetching || me.isLoading) return <PageLoading />
  if (me.error || nav.error || !user?.id || !canInspect(nav.data, env))
    return (
      <Panel>
        <ForbiddenState description={I.denied} />
      </Panel>
    )
  return (
    <InspectionPage
      key={JSON.stringify([env, user.id, user.subjectType])}
      env={env}
      actor={user.id}
      subject={user.subjectType}
    />
  )
}

function InspectionPage({ env, actor, subject }: { env: string; actor: string; subject?: string }) {
  const nav = useNavigation(env)
  const inspect = useInspection(env, actor, subject)
  const [open, setOpen] = useState(false)
  const canStartHosts = canInspectHosts(nav.data, env)
  return (
    <>
      <HostInspection
        env={env}
        allowed={inspect.hostAllowed}
        canStart={canStartHosts}
        canDispatch={hasNodeAccess(nav.data, env, 'node.salt:write')}
        overview={
          <Button variant="outline" onClick={() => setOpen(true)}>
            {H.overview}
          </Button>
        }
      />
      <FormDrawer
        open={open}
        readOnly
        size={720}
        title={H.overview}
        onClose={() => setOpen(false)}
        onSubmit={() => setOpen(false)}
      >
        <Overview inspect={inspect} />
      </FormDrawer>
    </>
  )
}

/** 登记概况：Go Agent 心跳和 Salt 主控登记的一次快照。计数写成描述列表，两张明细表不画框。 */
function Overview({ inspect }: { inspect: ReturnType<typeof useInspection> }) {
  const [onlyBad, setOnlyBad] = useState(false)
  const report = inspect.report
  const nodeRows = (report?.nodeFindings ?? []).filter((n) => !onlyBad || n.status !== 'online')
  const masterRows = report?.masterFindings ?? []
  const nodesId = 'inspection-nodes'
  const mastersId = 'inspection-masters'

  const exportCsv = () => {
    if (!report?.nodeFindings.length || !inspect.allowed()) return
    downloadCsv(
      INS.exportFile,
      [INS.cols.name, INS.cols.address, INS.cols.target, INS.cols.status, INS.cols.detail],
      report.nodeFindings.map((n) => [
        n.name,
        n.address,
        n.targetEnvironment,
        inspectNodeStatus(n.status).label,
        n.detail,
      ]),
    )
  }
  const paged = report?.nodeTotal !== undefined
  const loaded = { isLoading: false, isFetching: false, error: null, refetch: () => {} }
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <Button loading={inspect.pending} onClick={() => inspect.start()}>
          {inspect.pending ? INS.running : INS.start}
        </Button>
        {report && (
          <span className="text-muted-foreground">
            {report.inspectedAt ? INS.inspectedAt(formatTime(report.inspectedAt)) : I.noTime}
          </span>
        )}
      </div>
      <Hint>{I.scope}</Hint>
      {inspect.error && <Notice type="error">{inspect.error}</Notice>}
      {!report && !inspect.pending && !inspect.error && (
        <EmptyState title={H.overviewEmpty} description={H.overviewIntro} />
      )}
      {report && (
        <>
          {paged && (
            <div className="flex flex-wrap items-center justify-between gap-3">
              <span className="font-medium">
                {H.summaryTotal} · {H.nodeTotal} {report.nodeTotal} · {H.active}{' '}
                {report.onlineTotal} · {H.masterTotal} {report.masterTotal}
              </span>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  disabled={inspect.page === 1}
                  onClick={inspect.previous}
                >
                  {msg.common.prevPage}
                </Button>
                <span>
                  {H.page} {inspect.page}
                </span>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={!report.nextCursor}
                  onClick={inspect.next}
                >
                  {msg.common.nextPage}
                </Button>
              </div>
            </div>
          )}
          {!paged && (report.totalNodes >= nodeLimit || report.saltMasters >= masterLimit) && (
            <Notice type="warning">
              {report.totalNodes >= nodeLimit && <div>{I.nodeLimit}</div>}
              {report.saltMasters >= masterLimit && <div>{I.masterLimit}</div>}
            </Notice>
          )}
          <DescriptionList
            columns={2}
            items={[
              {
                label: paged ? H.summaryPage : I.online,
                value: `${report.onlineNodes} / ${report.totalNodes}`,
                hint: I.nodeScope,
              },
              {
                label: paged ? H.summaryMasterPage : I.masters,
                value: report.saltMasters,
                hint: I.masterScope,
              },
              { label: I.bindings, value: report.saltBindings, hint: I.notProbed },
              { label: I.files, value: report.managedFiles, hint: I.notVerified },
            ]}
          />
          <section aria-labelledby={nodesId}>
            <SectionTitle
              id={nodesId}
              extra={
                !!report.nodeFindings.length && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Switch
                      aria-label={INS.onlyBad}
                      size="sm"
                      checked={onlyBad}
                      onChange={setOnlyBad}
                    />
                    <span className="text-muted-foreground">{INS.onlyBad}</span>
                    <Button variant="outline" size="sm" onClick={exportCsv}>
                      <Download aria-hidden />
                      {paged ? H.exportPage : I.export}
                    </Button>
                  </div>
                )
              }
            >
              {INS.nodesTitle}
            </SectionTitle>
            <DataTable<InspectReport['nodeFindings'][number]>
              variant="inset"
              rowKey={(r) => r.nodeId}
              columns={[
                {
                  key: 'name',
                  title: INS.cols.name,
                  ellipsis: true,
                  render: (_, r) => <span className="font-semibold">{r.name}</span>,
                },
                {
                  key: 'addr',
                  title: INS.cols.address,
                  width: 132,
                  render: (_, r) => <Mono>{r.address}</Mono>,
                },
                {
                  key: 'target',
                  title: INS.cols.target,
                  width: 112,
                  render: (_, r) => r.targetEnvironment || msg.common.empty,
                },
                {
                  key: 'st',
                  title: INS.cols.status,
                  width: 96,
                  render: (_, r) => {
                    const st = inspectNodeStatus(r.status)
                    return <StatusDot tone={st.tone}>{st.label}</StatusDot>
                  },
                },
                {
                  key: 'detail',
                  title: INS.cols.detail,
                  ellipsis: true,
                  render: (_, r) => <span title={r.detail}>{r.detail || msg.common.empty}</span>,
                },
              ]}
              data={nodeRows}
              query={loaded}
              empty={{ title: report.totalNodes ? I.noProblems : I.emptyNodes }}
            />
          </section>
          <section aria-labelledby={mastersId}>
            <SectionTitle id={mastersId}>{INS.mastersTitle}</SectionTitle>
            <DataTable<InspectReport['masterFindings'][number]>
              variant="inset"
              rowKey={(r) => String(r.id)}
              columns={[
                {
                  key: 'ep',
                  title: INS.cols.endpoint,
                  ellipsis: true,
                  render: (_, r) => <Mono>{r.endpoint}</Mono>,
                },
                {
                  key: 'addr',
                  title: INS.cols.address,
                  width: 132,
                  render: (_, r) => <Mono>{r.address}</Mono>,
                },
                {
                  key: 'run',
                  title: INS.cols.running,
                  width: 112,
                  render: (_, r) => <Status domain="saltMaster" value={r.running || r.status} />,
                },
                {
                  key: 'detail',
                  title: INS.cols.detail,
                  ellipsis: true,
                  render: (_, r) => <span title={r.detail}>{r.detail || msg.common.empty}</span>,
                },
              ]}
              data={masterRows}
              query={loaded}
              empty={{ title: I.emptyMasters }}
            />
          </section>
        </>
      )}
    </div>
  )
}
