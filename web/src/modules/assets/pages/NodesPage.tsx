// 执行节点（docs/design/页面设计.md 7.15，P1）：Go Agent 列表（表格与蜂窝视图、凭据轮换、Agent 维护、受管文件）。
// Salt 通道和巡检是从工具栏进入的子页，不分页签（D54）：nodes/salt/{masters|bindings|files}、nodes/inspection。
import { useMemo, useState } from 'react'
import { Navigate, useLocation, useNavigate, useParams } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { HexGrid, type HexGroup, type HexItem } from '@/domain/Hex/HexGrid'
import { useNavigation, usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatTime } from '@/lib/format'
import { useListState } from '@/lib/list'
import { errorText, useAction } from '@/lib/query/action'
import { statusOptions } from '@/lib/status'
import {
  agentStatus,
  assetKeys,
  disableNode,
  provisionNode,
  rotateNode,
  rotateScriptKey,
  useAgentNodes,
  useManagedNodeFiles,
  type AgentNode,
  type ManagedNodeFile,
} from '../api'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { NodeServiceDrawer } from '../sections/NodeServiceDrawer'
import { PeerChecksDrawer } from '../sections/PeerChecksDrawer'
import { canInspect } from '../sections/inspection'
import {
  NodesInspectionSection,
  NodesSaltSection,
  SALT_SECTIONS,
  useNodeView,
  type SaltSection,
} from '../sections/NodesSaltInspectSection'
import s from '../assets.module.css'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  EmptyState,
  Form,
  FormDrawer,
  FormModal,
  Input,
  Modal,
  Mono,
  NameLink,
  NotFound,
  Notice,
  OneTimeSecret,
  Panel,
  RowActions,
  Select,
  Status,
  StatusDot,
  Time,
  TIME_WIDTH,
  Toolbar,
  type ToolbarProps,
  useConfirm,
} from '@/kit'

const N = msg.assets.nodes
const AG = N.agents

export function NodesPage() {
  const env = useRequiredEnvId()
  const { tab, section } = useParams()
  const { search } = useLocation()
  // 旧地址：nodes/agents 回到列表，nodes/salt 进主控分区，地址里的筛选和视图带过去
  if (tab === 'agents' && !section)
    return <Navigate to={envHref(env, 'assets/nodes') + search} replace />
  if (tab === 'salt' && !section)
    return <Navigate to={envHref(env, 'assets/nodes/salt/masters') + search} replace />
  if (tab === 'salt' && SALT_SECTIONS.includes(section as SaltSection))
    return <NodesSaltSection key={env} env={env} section={section as SaltSection} />
  if (tab === 'inspection' && !section) return <NodesInspectionSection key={env} env={env} />
  if (tab) return <NotFound />
  return <AgentsTab key={env} env={env} />
}

function AgentsTab({ env }: { env: string }) {
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const list = useListState({ filterKeys: ['status'] })
  const canWrite = perms.has('node.agent:write')
  const nodes = useAgentNodes(env)
  const navigate = useNavigate()
  const nav = useNavigation(env)

  const [enrollOpen, setEnrollOpen] = useState(false)
  const [rotated, setRotated] = useState<{ name: string; token: string } | null>(null)
  const [maintainNode, setMaintainNode] = useState<AgentNode | null>(null)
  const [filesNode, setFilesNode] = useState<AgentNode | null>(null)
  const [peerNode, setPeerNode] = useState<AgentNode | null>(null)
  const [serviceNode, setServiceNode] = useState<AgentNode | null>(null)

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase()
    const st = list.filters.status
    return (nodes.data ?? []).filter((n) => {
      if (n.projectId !== env) return false
      const cur = agentStatus(n)
      if (st && cur !== st) return false
      if (!kw) return true
      return n.name.toLowerCase().includes(kw) || n.address.includes(kw)
    })
  }, [env, nodes.data, list.q, list.filters.status])

  const view = useNodeView(
    rows.map((n) => n.id),
    list.pageSize,
  )
  const detail = rows.find((n) => n.id === view.detail)
  const page = Math.min(list.page, Math.max(1, Math.ceil(rows.length / list.pageSize)))
  const hexData = useMemo(() => {
    const counts: Record<string, number> = { ok: 0, err: 0, idle: 0 }
    const byTarget = new Map<string, HexItem[]>()
    for (const n of rows) {
      const st = agentStatus(n)
      const state = st === 'online' ? 'ok' : st === 'offline' ? 'err' : 'idle'
      const why =
        st === 'disabled'
          ? AG.whyDisabled
          : st === 'registered'
            ? AG.whyRegistered
            : st === 'online'
              ? AG.whyOnline(formatTime(n.lastSeen))
              : n.lastSeen
                ? AG.whyOffline(formatTime(n.lastSeen))
                : AG.whyOfflineNever
      counts[state] = (counts[state] ?? 0) + 1
      const g = n.environment
      const arr = byTarget.get(g) ?? []
      arr.push({ id: n.id, state, name: n.name, ip: n.address, why })
      byTarget.set(g, arr)
    }
    const groups: HexGroup[] = [...byTarget.entries()].map(([name, items]) => ({
      key: name,
      name: name || AG.noTarget,
      items,
    }))
    return { counts, groups }
  }, [rows])

  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate: [assetKeys.nodes(env)],
    onSuccess: (res) => setRotated({ name: res.name, token: res.token }),
  })

  const rotateKey = useAction((id: string) => rotateScriptKey(env, id), {
    success: (res) => AG.scriptKeyDone(res.keyVersion),
  })

  const disable = useAction((id: string) => disableNode(env, id), {
    invalidate: [assetKeys.nodes(env)],
    success: AG.disabled,
  })

  const cols: Column<AgentNode>[] = [
    {
      key: 'name',
      title: AG.cols.name,
      ellipsis: true,
      render: (_, r) => (
        <NameLink onClick={() => view.open(r.id)} pressed={view.detail === r.id}>
          {r.name}
        </NameLink>
      ),
    },
    { key: 'addr', title: AG.cols.address, width: 136, render: (_, r) => <Mono>{r.address}</Mono> },
    {
      key: 'target',
      title: AG.cols.target,
      width: 112,
      render: (_, r) => r.environment || msg.common.empty,
    },
    {
      key: 'st',
      title: AG.cols.status,
      width: 104,
      render: (_, r) => <Status domain="agent" value={agentStatus(r)} />,
    },
    {
      key: 'seen',
      title: AG.cols.seen,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.lastSeen} />,
    },
    {
      key: 'ops',
      title: AG.cols.actions,
      width: 244,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'files', label: AG.files, onClick: () => setFilesNode(r) },
            canWrite &&
              !r.disabledAt && {
                key: 'maint',
                label: AG.maintain,
                onClick: () => setMaintainNode(r),
              },
            {
              key: 'svc',
              label: msg.assets.nodes.service.action,
              onClick: () => setServiceNode(r),
            },
            { key: 'peer', label: msg.assets.nodes.peer.action, onClick: () => setPeerNode(r) },
            canWrite &&
              !r.disabledAt && {
                key: 'rot',
                label: AG.rotate,
                onClick: () =>
                  void confirm({
                    title: AG.rotateTitle(r.name),
                    content: AG.rotateBody,
                    okText: AG.rotateOk,
                    warning: true,
                    onOk: () => rotate.mutateAsync(r.id),
                  }),
              },
            canWrite &&
              !r.disabledAt && {
                key: 'skey',
                label: AG.scriptKey,
                onClick: () =>
                  void confirm({
                    title: AG.scriptKeyTitle(r.name),
                    content: AG.scriptKeyBody,
                    okText: AG.scriptKeyOk,
                    warning: true,
                    onOk: () => rotateKey.mutateAsync(r.id),
                  }),
              },
            canWrite &&
              !r.disabledAt && {
                key: 'dis',
                label: AG.disable,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: AG.disableTitle(r.name),
                    content: AG.disableBody,
                    okText: AG.disable,
                    danger: true,
                    onOk: () => disable.mutateAsync(r.id),
                  }),
              },
          ]}
        />
      ),
    },
  ]

  const toolbar: ToolbarProps = {
    search: { value: list.q, onChange: list.setQ, placeholder: AG.search },
    filters: [
      {
        key: 'status',
        label: AG.status,
        value: list.filters.status,
        onChange: (v) => list.setFilter('status', v),
        options: statusOptions('agent', ['online', 'offline', 'registered', 'disabled']),
      },
    ],
    filtered: list.filtered,
    onReset: list.reset,
    updatedAt: nodes.dataUpdatedAt || undefined,
    onRefresh: () => void nodes.refetch(),
    refreshing: nodes.isFetching,
    tools: view.switcher,
    // 两条执行通道各自的子页：Salt 通道（主控、Minion 归属、受管文件）和巡检
    actions: (
      <>
        <Button
          variant="outline"
          onClick={() => navigate(envHref(env, 'assets/nodes/salt/masters'))}
        >
          {N.pages.salt}
        </Button>
        {canInspect(nav.data, env) && (
          <Button
            variant="outline"
            onClick={() => navigate(envHref(env, 'assets/nodes/inspection'))}
          >
            {N.pages.inspection}
          </Button>
        )}
        {canWrite && (
          <Button onClick={() => setEnrollOpen(true)}>
            <Plus aria-hidden />
            {msg.assets.hosts.enroll}
          </Button>
        )}
      </>
    ),
  }

  return (
    <>
      {!view.hex ? (
        <DataTable<AgentNode>
          id="assets.agents"
          toolbar={toolbar}
          selection={view.selection}
          rowKey={(r) => r.id}
          columns={cols}
          data={rows.slice((page - 1) * list.pageSize, page * list.pageSize)}
          total={rows.length}
          page={page}
          pageSize={list.pageSize}
          onPageChange={list.setPage}
          query={nodes}
          empty={
            list.filtered
              ? {
                  title: AG.noMatch,
                  action: (
                    <Button variant="outline" size="sm" onClick={list.reset}>
                      {msg.common.reset}
                    </Button>
                  ),
                }
              : { title: AG.empty, description: AG.emptyDesc }
          }
        />
      ) : (
        <Panel padding="none">
          <Toolbar {...toolbar} />
          <div className={s.hexBody}>
            {rows.length === 0 ? (
              <EmptyState title={AG.empty} description={AG.emptyDesc} />
            ) : (
              <>
                <div
                  className="flex flex-wrap items-center gap-2"
                  role="group"
                  aria-label={msg.common.legend}
                >
                  {(['ok', 'err', 'idle'] as const).map((st) => (
                    <Button
                      variant={view.grid.hidden.includes(st) ? 'ghost' : 'outline'}
                      size="sm"
                      key={st}
                      aria-pressed={!view.grid.hidden.includes(st)}
                      onClick={() => view.toggle(st)}
                    >
                      <StatusDot
                        tone={st === 'ok' ? 'success' : st === 'err' ? 'error' : 'neutral'}
                      >
                        {AG.hexLabels[st]} <b>{hexData.counts[st]}</b>
                      </StatusDot>
                    </Button>
                  ))}
                </div>
                <HexGrid
                  {...view.grid}
                  mode="node"
                  groups={hexData.groups}
                  labels={AG.hexLabels}
                  ariaLabel={AG.hexAria}
                />
                {view.summary}
              </>
            )}
          </div>
        </Panel>
      )}

      <FormDrawer
        title={detail?.name ?? ''}
        size={480}
        open={!!detail}
        readOnly
        onClose={() => view.open('')}
        onSubmit={() => {}}
      >
        {detail && (
          <DescriptionList
            columns={1}
            items={[
              { label: AG.cols.address, value: <Mono>{detail.address}</Mono> },
              { label: AG.cols.target, value: detail.environment || AG.noTarget },
              {
                label: AG.cols.status,
                value: <Status domain="agent" value={agentStatus(detail)} />,
              },
              { label: AG.cols.seen, value: <Time value={detail.lastSeen} /> },
            ]}
          />
        )}
      </FormDrawer>
      <EnrollDrawer env={env} open={enrollOpen} onClose={() => setEnrollOpen(false)} />
      <Modal
        open={!!rotated}
        title={rotated ? AG.rotatedTitle(rotated.name) : ''}
        onClose={() => setRotated(null)}
        footer={<Button onClick={() => setRotated(null)}>{msg.common.close}</Button>}
        width={520}
      >
        {rotated && (
          <OneTimeSecret
            secret={rotated.token}
            warning={AG.rotatedWarning}
            filename="agent-token.txt"
          />
        )}
      </Modal>
      {maintainNode && (
        <MaintainModal env={env} node={maintainNode} onClose={() => setMaintainNode(null)} />
      )}
      {filesNode && (
        <NodeFilesDrawer env={env} node={filesNode} onClose={() => setFilesNode(null)} />
      )}
      {serviceNode && (
        <NodeServiceDrawer
          env={env}
          node={serviceNode}
          canControl={canWrite && perms.has('node.service:control')}
          onClose={() => setServiceNode(null)}
        />
      )}
      {peerNode && (
        <PeerChecksDrawer
          env={env}
          node={peerNode}
          nodes={(nodes.data ?? []).filter((n) => n.projectId === env)}
          canWrite={canWrite}
          onClose={() => setPeerNode(null)}
        />
      )}
    </>
  )
}

function MaintainModal({
  env,
  node,
  onClose,
}: {
  env: string
  node: AgentNode
  onClose: () => void
}) {
  const M = N.maintain
  const [form] = Form.useForm<{ action: 'install' | 'upgrade' | 'uninstall'; version: string }>()
  const submit = useAction(
    (v: { action: 'install' | 'upgrade' | 'uninstall'; version: string }) =>
      provisionNode(env, node.id, v.action, v.version.trim()),
    {
      success: M.queued,
      errorToast: false,
      onSuccess: onClose,
    },
  )
  return (
    <FormModal
      open
      width={520}
      title={M.title(node.name)}
      submitText={M.submit}
      submitting={submit.isPending}
      onClose={onClose}
      onSubmit={() => void form.validateFields().then((v) => submit.mutate(v))}
    >
      <Form form={form} initialValues={{ action: 'upgrade', version: '' }}>
        {!!submit.error && <Notice type="error">{errorText(submit.error)}</Notice>}
        <Form.Item name="action" label={M.action}>
          <Select options={Object.entries(M.actions).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        <Form.Item
          name="version"
          label={M.version}
          extra={M.versionHelp}
          rules={[{ required: true, message: M.versionRequired }]}
        >
          <Input />
        </Form.Item>
      </Form>
    </FormModal>
  )
}

function NodeFilesDrawer({
  env,
  node,
  onClose,
}: {
  env: string
  node: AgentNode
  onClose: () => void
}) {
  const files = useManagedNodeFiles(env, node.id)
  const raw = files.data
  const items: ManagedNodeFile[] = Array.isArray(raw)
    ? raw
    : raw &&
        typeof raw === 'object' &&
        'items' in raw &&
        Array.isArray((raw as { items: unknown }).items)
      ? (raw as { items: ManagedNodeFile[] }).items
      : []
  return (
    <FormDrawer
      open
      size={720}
      title={AG.filesTitle(node.name)}
      readOnly
      onClose={onClose}
      onSubmit={onClose}
    >
      {/* 读到了、一个文件都没有：抽屉里只放空态，撑满抽屉居中（DESIGN.md 5.13），不贴在表头下面 */}
      {files.isSuccess && !items.length ? (
        <EmptyState title={AG.filesEmpty} />
      ) : (
        <DataTable<ManagedNodeFile>
          variant="inset"
          noFoot
          rowKey={(r) => String(r.destination ?? r.path ?? Math.random())}
          columns={[
            {
              key: 'dst',
              title: N.salt.files.cols.destination,
              render: (_, r) => <Mono>{String(r.destination ?? r.path ?? msg.common.empty)}</Mono>,
            },
            {
              key: 'sha',
              title: N.salt.files.cols.sha256,
              width: 160,
              render: (_, r) => (
                <Mono>{r.sha256 ? String(r.sha256).slice(0, 12) : msg.common.empty}</Mono>
              ),
            },
          ]}
          data={items}
          query={files}
          empty={{ title: AG.filesEmpty }}
        />
      )}
    </FormDrawer>
  )
}
