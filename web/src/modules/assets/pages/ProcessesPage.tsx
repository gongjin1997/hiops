// 进程管理（docs/design/页面设计.md 7.10，P1）：登记与主机关联的进程定义。
import { useMemo, useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import {
  DefinitionDrawer,
  hostList,
  useDefinitionForm,
  useDefinitionWrite,
} from '../definitionForm'
import L from '../definitionMessages.json'
import { useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import {
  assetKeys,
  deleteProcess,
  saveProcess,
  useProcesses,
  type ProcessDef,
  type ProcessInput,
} from '../api'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Form,
  Input,
  Mono,
  NumberInput,
  RowActions,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const P = msg.assets.processes

export function ProcessesPage() {
  const env = useRequiredEnvId()
  const canWrite = useDefinitionWrite(env, 'processes')
  return (
    <ConfirmProvider key={JSON.stringify([env, canWrite])}>
      <ProcessList env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function ProcessList({ env, canWrite }: { env: string; canWrite: boolean }) {
  const confirm = useConfirm()
  const list = useListState()

  const [editing, setEditing] = useState<ProcessDef | 'new' | null>(null)
  const query = useProcesses(env)
  const del = useAction((id: string) => deleteProcess(env, id), {
    invalidate: [assetKeys.processes(env)],
    success: P.removed,
  })

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase()
    return (query.data ?? []).filter(
      (r) =>
        !k || r.name.toLowerCase().includes(k) || (r.processName ?? '').toLowerCase().includes(k),
    )
  }, [query.data, list.q])

  const cols: Column<ProcessDef>[] = [
    { key: 'name', title: P.cols.name, dataIndex: 'name', ellipsis: true },
    {
      key: 'proc',
      title: P.cols.process,
      width: 144,
      render: (_, r) => (r.processName ? <Mono>{r.processName}</Mono> : msg.common.empty),
    },
    {
      key: 'port',
      title: P.cols.port,
      width: 100,
      align: 'right',
      render: (_, r) => (r.port ? <Mono>{String(r.port)}</Mono> : msg.common.empty),
    },
    {
      key: 'dir',
      title: P.cols.dir,
      ellipsis: true,
      render: (_, r) => (r.workDir ? <Mono>{r.workDir}</Mono> : msg.common.empty),
    },
    {
      key: 'hosts',
      title: P.cols.hosts,
      width: 110,
      align: 'right',
      render: (_, r) => P.hostsCount(hostList(r.hostNames).length),
    },
    {
      key: 'upd',
      title: P.cols.updated,
      width: TIME_WIDTH,
      render: (_, r) => (r.updatedAt ? <Time value={r.updatedAt} /> : msg.common.empty),
    },
    {
      key: 'ops',
      title: P.cols.actions,
      width: 132,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && { key: 'edit', label: P.edit, onClick: () => setEditing(r) },
            canWrite && {
              key: 'del',
              label: P.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: P.removeTitle(r.name),
                  content: P.removeBody,
                  okText: P.remove,
                  danger: true,
                  onOk: () => del.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<ProcessDef>
        id="assets.processes"
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.q.trim() ? { title: P.noMatch } : { title: P.empty, description: P.emptyDesc }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: P.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite ? (
            <Button onClick={() => setEditing('new')}>
              <Plus />
              {P.add}
            </Button>
          ) : undefined,
        }}
      />
      {canWrite && editing && (
        <ProcessEditor
          env={env}
          record={editing === 'new' ? undefined : editing}
          close={() => setEditing(null)}
        />
      )}
    </>
  )
}

function ProcessEditor({
  env,
  record,
  close,
}: {
  env: string
  record?: ProcessDef
  close: () => void
}) {
  const initial: ProcessInput = {
    name: record?.name ?? '',
    processName: record?.processName ?? '',
    port: record?.port ?? 0,
    workDir: record?.workDir ?? '',
    hostNames: hostList(record?.hostNames),
  }
  const editor = useDefinitionForm<ProcessInput>(
    env,
    'processes',
    record?.id,
    (v) =>
      saveProcess(env, record?.id, {
        name: v.name.trim(),
        processName: v.processName.trim(),
        port: v.port ?? 0,
        workDir: v.workDir.trim(),
        hostNames: v.hostNames,
      }),
    close,
  )

  return (
    <DefinitionDrawer {...editor.drawer} title={record ? P.editTitle : P.addTitle} size={720}>
      <Form {...editor.formProps} initialValues={initial}>
        <Form.Item
          name="name"
          label={P.name}
          validateTrigger="onBlur"
          rules={[{ required: true, whitespace: true, message: L.requiredProcess }]}
        >
          <Input />
        </Form.Item>
        <Form.Item name="processName" label={P.process} extra={P.processHelp}>
          <Input />
        </Form.Item>
        <Form.Item
          name="port"
          label={P.port}
          validateTrigger="onBlur"
          rules={[{ type: 'integer', min: 0, max: 65535, message: L.integerPort }]}
        >
          <NumberInput clampOnBlur={false} />
        </Form.Item>
        <Form.Item name="workDir" label={P.dir}>
          <Input />
        </Form.Item>
        <div ref={editor.picker}>
          <Form.Item name="hostNames" label={P.hosts}>
            <ProcessHosts env={env} disabled={editor.pending} />
          </Form.Item>
        </div>
      </Form>
    </DefinitionDrawer>
  )
}

function ProcessHosts({
  value,
  onChange,
  env,
  id,
  disabled,
  'aria-invalid': invalid,
}: {
  env: string
  id?: string
  value?: string[]
  onChange?: (names: string[]) => void
  disabled: boolean
  'aria-invalid'?: boolean
}) {
  return (
    <HostPicker
      env={env}
      id={id}
      disabled={disabled}
      value={value ?? []}
      onChange={(names) => onChange?.(names)}
      valueKey="hostName"
      status={invalid ? 'error' : undefined}
    />
  )
}
