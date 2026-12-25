// Minion 归属：哪台主机归哪个主控管、Minion ID 是什么。巡检、命令和分发都按它找主控。
import { useEffect, useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormEditor,
  Hint,
  Input,
  KindName,
  Mono,
  RowActions,
  Select,
  Time,
  TIME_WIDTH,
  Tooltip,
  useConfirm,
} from '@/kit'
import { envHref } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  assetKeys,
  deleteSaltBinding,
  type SaltBinding,
  type SaltMaster,
  saveSaltBinding,
  useHosts,
  useSaltBindings,
  useSaltMasters,
} from '../api'
import MESSAGES from './messages.json'
import { ReplyDrawer } from './Operations'
import { useSaltWrite } from './useSaltWrite'

const B = msg.assets.nodes.salt.bindings

interface BindingForm {
  assetId: string
  masterId: number
  minionId: string
}

function BindingEditor({
  env,
  binding,
  masters,
  taken,
  onClose,
}: {
  env: string
  /** 不传就是新登记 */
  binding?: SaltBinding
  masters: SaltMaster[]
  /** 已经登记过的主机，不再列出来 */
  taken: Set<string>
  onClose: () => void
}) {
  const [form] = Form.useForm<BindingForm>()
  const hosts = useHosts(env)
  // 退役的、已经有 Go Agent 的主机不能归到 Salt
  const options = (hosts.data ?? [])
    .filter(
      (h) =>
        h.id === binding?.assetId ||
        (h.lifecycleStatus !== 'retired' &&
          !h.retiredAt &&
          !h.goNodeId &&
          h.channelType !== 'agent' &&
          !taken.has(h.id)),
    )
    .map((h) => ({ value: h.id, label: `${h.hostName} (${h.address})` }))
  return (
    <FormEditor<BindingForm>
      title={binding ? B.editTitle : B.addTitle}
      form={form}
      initial={
        binding
          ? { assetId: binding.assetId, masterId: binding.masterId, minionId: binding.minionId }
          : { masterId: masters[0]?.id }
      }
      save={(v) => {
        const host = hosts.data?.find((h) => h.id === v.assetId)
        return saveSaltBinding(env, {
          assetId: v.assetId,
          hostName: host?.hostName ?? binding?.hostName ?? v.assetId,
          hostIp: host?.address ?? binding?.hostIp ?? '',
          masterId: v.masterId,
          minionId: v.minionId.trim(),
        })
      }}
      submitText={msg.common.save}
      saved={B.saved}
      invalidate={[assetKeys.saltBindings(env), assetKeys.saltFiles(env), assetKeys.hosts(env)]}
      onClose={onClose}
    >
      <Form.Item name="assetId" label={B.host} rules={[{ required: true }]}>
        <Select searchable disabled={!!binding} options={options} />
      </Form.Item>
      <Form.Item name="masterId" label={B.master} rules={[{ required: true }]}>
        <Select
          options={masters.map((m) => ({ value: m.id, label: `${m.endpoint} (${m.address})` }))}
        />
      </Form.Item>
      <Form.Item
        name="minionId"
        label={B.minion}
        extra={B.minionHelp}
        rules={[
          { required: true },
          { pattern: /^[A-Za-z0-9._-]{1,128}$/, message: B.invalidMinion },
        ]}
      >
        <Input />
      </Form.Item>
    </FormEditor>
  )
}

export function Bindings({ env }: { env: string }) {
  const confirm = useConfirm()
  const list = useListState()
  const { canWrite, allowed, canReadHosts, canInspect } = useSaltWrite(env)
  const canBind = canWrite && canReadHosts
  const bindings = useSaltBindings(env)
  const masters = useSaltMasters(env)
  const [editing, edit] = useState<SaltBinding | 'new'>()
  const [reply, showReply] = useState(false)
  useEffect(() => {
    if (!canBind) edit(undefined)
  }, [canBind])
  const rows = useMemo(() => {
    const q = list.q.toLowerCase()
    return (bindings.data ?? []).filter((b) =>
      [b.hostName, b.hostIp, b.minionId, b.masterIp].some((v) => v?.toLowerCase().includes(q)),
    )
  }, [bindings.data, list.q])
  const remove = useAction((assetId: string) => deleteSaltBinding(env, assetId), {
    invalidate: [assetKeys.saltBindings(env), assetKeys.saltFiles(env), assetKeys.hosts(env)],
    errorToast: false,
    success: B.removed,
  })

  const columns: Column<SaltBinding>[] = [
    {
      // 主机名和 IP 总是一起看，合成一列
      key: 'host',
      title: B.cols.host,
      ellipsis: true,
      render: (_, r) => (
        <span className="inline-flex max-w-full items-center gap-2 align-middle">
          <KindName
            kind="host"
            strong
            to={canReadHosts ? envHref(env, `assets/hosts/${enc(r.assetId)}`) : undefined}
          >
            {r.hostName}
          </KindName>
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
      showFrom: 960,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: B.cols.actions,
      width: 120,
      render: (_, r) => (
        <RowActions
          actions={[
            canBind && { key: 'edit', label: B.edit, onClick: () => edit(r) },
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
                    if (allowed()) await remove.mutateAsync(r.assetId)
                  },
                }),
            },
          ]}
        />
      ),
    })
  const noMasters = !masters.data?.length

  return (
    <>
      <DataTable<SaltBinding>
        id="assets.saltBindings"
        variant="bare"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: B.search },
          updatedAt: bindings.dataUpdatedAt || undefined,
          onRefresh: () => void bindings.refetch(),
          refreshing: bindings.isFetching,
          actions: (
            <>
              {canInspect && (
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
                  <Button disabled={noMasters} onClick={() => edit('new')}>
                    <Plus aria-hidden />
                    {B.add}
                  </Button>
                </Tooltip>
              )}
            </>
          ),
        }}
        rowKey={(r) => r.assetId}
        columns={columns}
        data={rows}
        query={bindings}
        empty={{ title: B.empty, description: B.emptyDesc }}
        noMatch={list.filtered && { title: B.noMatch, onClear: list.reset }}
      />
      {reply && canInspect && (
        <ReplyDrawer
          env={env}
          bindings={bindings.error ? [] : (bindings.data ?? [])}
          close={() => showReply(false)}
        />
      )}
      {editing && canBind && (
        <BindingEditor
          env={env}
          binding={editing === 'new' ? undefined : editing}
          masters={masters.data ?? []}
          taken={new Set((bindings.data ?? []).map((b) => b.assetId))}
          onClose={() => edit(undefined)}
        />
      )}
    </>
  )
}
