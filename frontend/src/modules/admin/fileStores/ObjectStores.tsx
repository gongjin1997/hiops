// 集成配置 · 对象存储（页面设计「集成配置」）：为环境登记文件收集用的对象存储。选用在环境详情里。
import { useState } from 'react'
import { Plus } from 'lucide-react'
import type { FileStoreEntry } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { removeStore, storeKeys, testStore, useStores } from './api'
import L from './messages.json'
import { StoreEditor } from './StoreEditor'
import {
  Button,
  type Column,
  DataTable,
  Hint,
  Mono,
  NameLink,
  RowActions,
  toast,
  useConfirm,
} from '@/kit'

const C = msg.admin.common

export function ObjectStores() {
  const write = usePermissions(undefined).has('system.integration:write')
  const stores = useStores()
  const envs = useEnvironments()
  const confirm = useConfirm()
  const [editing, setEditing] = useState<{ record?: FileStoreEntry }>()

  const test = useAction(testStore, {
    onSuccess: ({ passed }, store) =>
      void (passed ? toast.success(L.passed + store.name) : toast.error(L.failed + store.name)),
  })
  const remove = useAction(removeStore, { invalidate: [storeKeys.list], success: C.deleted })
  const askRemove = (store: FileStoreEntry) =>
    void confirm({
      title: `${L.remove} · ${store.name}`,
      content: L.removeHint,
      okText: C.delete,
      danger: true,
      onOk: () => remove.mutateAsync(store),
    })

  const columns: Column<FileStoreEntry>[] = [
    {
      key: 'name',
      title: L.name,
      width: 116,
      maxWidth: 240,
      render: (_, r) =>
        write ? (
          <NameLink onClick={() => setEditing({ record: r })}>{r.name}</NameLink>
        ) : (
          <strong>{r.name}</strong>
        ),
    },
    {
      key: 'env',
      title: L.env,
      width: 96,
      maxWidth: 200,
      render: (_, r) => envs.data?.find((env) => env.id === r.envId)?.name ?? r.envId,
    },
    {
      key: 'endpoint',
      title: L.endpoint,
      width: 220,
      maxWidth: 360,
      render: (_, r) => <Mono>{r.config.endpoint}</Mono>,
    },
    {
      key: 'bucket',
      title: L.bucket,
      width: 108,
      maxWidth: 220,
      render: (_, r) => r.config.bucket,
    },
    {
      key: 'region',
      title: L.region,
      width: 112,
      showFrom: 960,
      render: (_, r) => r.config.region || msg.common.empty,
    },
  ]
  if (write)
    columns.push({
      key: 'ops',
      title: C.actions,
      width: 152,
      render: (_, r) => (
        <RowActions
          actions={[
            {
              key: 'test',
              label: C.test,
              disabled: test.isPending,
              disabledReason: C.testing,
              onClick: () => test.mutate(r),
            },
            { key: 'edit', label: C.edit, onClick: () => setEditing({ record: r }) },
            { key: 'delete', label: C.delete, danger: true, onClick: () => askRemove(r) },
          ]}
        />
      ),
    })

  return (
    <>
      <DataTable<FileStoreEntry>
        id="admin.objectStores"
        variant="bare"
        toolbar={{
          children: <Hint>{L.intro}</Hint>,
          updatedAt: stores.dataUpdatedAt || undefined,
          onRefresh: () => void stores.refetch(),
          refreshing: stores.isFetching,
          actions: write && (
            <Button onClick={() => setEditing({})}>
              <Plus aria-hidden />
              {L.add}
            </Button>
          ),
        }}
        rowKey={(r) => r.id}
        columns={columns}
        data={stores.data}
        query={stores}
        empty={{ title: L.empty }}
      />
      {write && editing && (
        <StoreEditor record={editing.record} onClose={() => setEditing(undefined)} />
      )}
    </>
  )
}
