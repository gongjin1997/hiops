// Salt 主控：登记、编辑、连接检查、删除。
import { useEffect, useState } from 'react'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormEditor,
  Input,
  Mono,
  PasswordInput,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { useAction } from '@/lib/query/action'
import {
  assetKeys,
  createSaltMaster,
  deleteSaltMaster,
  type SaltMaster,
  useSaltMasters,
} from '../api'
import { isValidIpAddress } from '../util'
import { SaltAccess } from './access'
import { type MasterAction, MasterActions } from './MasterActions'
import MESSAGES from './messages.json'
import { useSaltWrite } from './useSaltWrite'

const M = msg.assets.nodes.salt.masters

interface MasterForm {
  endpoint: string
  address: string
  username: string
  password: string
}

function NewMaster({ env, onClose }: { env: string; onClose: () => void }) {
  const [form] = Form.useForm<MasterForm>()
  return (
    <FormEditor<MasterForm>
      title={M.addTitle}
      form={form}
      initial={{}}
      save={(v) => createSaltMaster(env, v)}
      submitText={M.add}
      saved={M.added}
      invalidate={[assetKeys.saltMasters(env)]}
      onClose={onClose}
    >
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
    </FormEditor>
  )
}

export function Masters({ env }: { env: string }) {
  const confirm = useConfirm()
  const { canWrite, allowed } = useSaltWrite(env)
  const masters = useSaltMasters(env)
  const [adding, setAdding] = useState(false)
  const [action, choose] = useState<MasterAction>()
  useEffect(() => {
    if (!canWrite) setAdding(false)
  }, [canWrite])
  const remove = useAction((id: number) => deleteSaltMaster(env, id), {
    invalidate: [
      assetKeys.saltMasters(env),
      assetKeys.saltBindings(env),
      assetKeys.saltFiles(env),
      assetKeys.hosts(env),
    ],
    errorToast: false,
    success: M.removed,
  })

  const columns: Column<SaltMaster>[] = [
    {
      key: 'ep',
      title: M.cols.endpoint,
      ellipsis: true,
      render: (_, r) => <Mono>{r.endpoint}</Mono>,
    },
    { key: 'addr', title: M.cols.address, width: 120, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: 'user', title: M.cols.user, width: 120, showFrom: 960, render: (_, r) => r.username },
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
  ]
  if (canWrite)
    columns.push({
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
                    if (allowed()) await remove.mutateAsync(r.id)
                  },
                }),
            },
          ]}
        />
      ),
    })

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
            <Button onClick={() => setAdding(true)}>
              <Plus aria-hidden />
              {M.add}
            </Button>
          ),
        }}
        rowKey={(r) => String(r.id)}
        columns={columns}
        data={masters.data ?? []}
        query={masters}
        empty={{ title: M.empty, description: M.emptyDesc }}
      />
      {adding && canWrite && <NewMaster env={env} onClose={() => setAdding(false)} />}
      {action && canWrite && (
        <SaltAccess env={env} need="manage">
          {(access) => (
            <MasterActions action={action} access={access} close={() => choose(undefined)} />
          )}
        </SaltAccess>
      )}
    </>
  )
}
