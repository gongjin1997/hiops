// 进程管理（页面设计「进程管理」，列表模式）：登记进程，看它在每台主机上有没有运行。
import { useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown, Plus } from 'lucide-react'
import { useSheet } from '@/domain/Sheet/useSheet'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Drawer,
  Hint,
  KindIcon,
  Mono,
  NameLink,
  RowActions,
  Status,
  StatusDot,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { statusOf, statusOptions } from '@/lib/status'
import { assetKeys, deleteProcess, type ProcessDef, type ProcessHost, useProcesses } from '../api'
import { ProcessEditor } from '../definitions/ProcessEditor'

const P = msg.assets.processes
const SHEET = { path: '/cmdb/processes', label: P.sheet }
/** 最要紧的排前面 */
const STATES: ProcessHost['state'][] = ['missing', 'running', 'unknown']

export function ProcessesPage() {
  const env = useRequiredEnvId()
  const canWrite = usePermissions(env).has('cmdb.asset:write')
  // 换环境或失去权限时重新开始，不留下已经打开的表单
  return (
    <ConfirmProvider key={JSON.stringify([env, canWrite])}>
      <Processes env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function Processes({ env, canWrite }: { env: string; canWrite: boolean }) {
  const confirm = useConfirm()
  const client = useQueryClient()
  const list = useListState({ filterKeys: ['state'] })
  const [editing, setEditing] = useState<ProcessDef | 'new'>()
  const [viewing, setViewing] = useState<string>()
  const query = useProcesses(env)
  const remove = useAction((id: string) => deleteProcess(env, id), {
    invalidate: [assetKeys.processes(env)],
    success: P.removed,
    errorToast: false,
  })
  const sheet = useSheet({
    env,
    source: SHEET,
    unit: P.unit,
    canImport: canWrite,
    onDone: () => void client.invalidateQueries({ queryKey: assetKeys.processes(env) }),
  })

  const { state } = list.filters
  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase()
    return (query.data ?? []).filter(
      (r) =>
        (!state || r.hosts.some((h) => h.state === state)) &&
        (!k ||
          [r.name, r.processName, ...r.hosts.map((h) => h.hostName)].some((v) =>
            v.toLowerCase().includes(k),
          )),
    )
  }, [query.data, list.q, state])

  const columns: Column<ProcessDef>[] = [
    {
      key: 'name',
      title: P.cols.name,
      ellipsis: true,
      render: (_, r) => (
        <NameLink icon={<KindIcon kind="process" />} onClick={() => setViewing(r.id)}>
          {r.name}
        </NameLink>
      ),
    },
    {
      key: 'process',
      title: P.cols.process,
      width: 160,
      ellipsis: true,
      render: (_, r) => (r.processName ? <Mono>{r.processName}</Mono> : msg.common.empty),
    },
    {
      key: 'port',
      title: P.cols.port,
      width: 88,
      align: 'right',
      render: (_, r) => r.port || msg.common.empty,
    },
    {
      key: 'dir',
      title: P.cols.dir,
      showFrom: 1180,
      ellipsis: true,
      render: (_, r) => (r.workDir ? <Mono>{r.workDir}</Mono> : msg.common.empty),
    },
    {
      key: 'hosts',
      title: P.cols.hosts,
      width: 260,
      render: (_, r) =>
        r.hosts.length ? (
          <span className="flex flex-wrap gap-x-3">
            {STATES.map((value) => {
              const n = r.hosts.filter((h) => h.state === value).length
              const { tone, label } = statusOf('process', value)
              return (
                n > 0 && (
                  <StatusDot key={value} tone={tone}>
                    {label} <span className="tabular-nums">{n}</span>
                  </StatusDot>
                )
              )
            })}
          </span>
        ) : (
          <Hint>{P.noHosts}</Hint>
        ),
    },
    {
      key: 'updated',
      title: P.cols.updated,
      width: TIME_WIDTH,
      showFrom: 960,
      render: (_, r) => (r.updatedAt ? <Time value={r.updatedAt} /> : msg.common.empty),
    },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: P.cols.actions,
      width: 112,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: 'edit', label: P.edit, onClick: () => setEditing(r) },
            {
              key: 'remove',
              label: P.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: P.removeTitle(r.name),
                  content: P.removeBody,
                  okText: P.remove,
                  danger: true,
                  onOk: () => remove.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    })

  return (
    <>
      <DataTable<ProcessDef>
        id="assets.processes"
        columns={columns}
        data={rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        rowKey={(r) => r.id}
        query={query}
        empty={{ title: P.empty, description: P.emptyDesc }}
        noMatch={list.filtered && { title: P.noMatch, onClear: list.reset }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: P.search },
          filters: [
            {
              key: 'state',
              label: P.state,
              value: state,
              onChange: (v) => list.setFilter('state', v),
              options: statusOptions('process'),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: (
            <>
              <ActionMenu items={sheet.menu(list.filtered ? rows.map((r) => r.id) : undefined)}>
                <Button variant="outline">
                  {msg.common.more}
                  <ChevronDown aria-hidden />
                </Button>
              </ActionMenu>
              {canWrite && (
                <Button onClick={() => setEditing('new')}>
                  <Plus aria-hidden />
                  {P.add}
                </Button>
              )}
            </>
          ),
        }}
      />
      {canWrite && editing && (
        <ProcessEditor
          env={env}
          record={editing === 'new' ? undefined : editing}
          onClose={() => setEditing(undefined)}
        />
      )}
      {viewing && <ProcessHosts env={env} id={viewing} onClose={() => setViewing(undefined)} />}
      {sheet.dialog}
    </>
  )
}

function ProcessHosts({ env, id, onClose }: { env: string; id: string; onClose: () => void }) {
  // 从列表的查询里取：列表刷新后，打开着的抽屉也是新的
  const query = useProcesses(env)
  const process = query.data?.find((p) => p.id === id)
  const C = P.hostCols
  return (
    <Drawer open size={720} title={P.hostsTitle(process?.name ?? '')} onClose={onClose}>
      <div className="flex flex-col gap-3">
        <Hint>{P.hostsNote}</Hint>
        <DataTable<ProcessHost>
          variant="inset"
          noFoot
          rowKey={(r) => r.id}
          columns={[
            {
              key: 'host',
              title: C.host,
              render: (_, r) => (
                <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}/processes`)}>
                  {r.hostName}
                </NameLink>
              ),
            },
            { key: 'ip', title: C.ip, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
            {
              key: 'state',
              title: C.state,
              width: 116,
              render: (_, r) => <Status domain="process" value={r.state} />,
            },
            {
              key: 'seen',
              title: C.seen,
              width: TIME_WIDTH,
              render: (_, r) => (r.observedAt ? <Time value={r.observedAt} /> : msg.common.empty),
            },
          ]}
          data={process?.hosts}
          query={query}
          empty={{ title: P.noHosts }}
        />
      </div>
    </Drawer>
  )
}
