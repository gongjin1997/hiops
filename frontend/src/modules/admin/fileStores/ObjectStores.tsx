// 平台选用制品桶。收集存储在相应环境的详情页选用。
import { useState } from 'react'
import type { FileStoreEntry } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { removeStore, selectArtifacts, storeKeys, testStore, useStores } from './api'
import L from './messages.json'
import { StoreEditor } from './StoreEditor'
import { type Column, DataTable, Hint, Mono, NameLink, RowActions, toast, useConfirm } from '@/kit'

const C = msg.admin.common

export function ObjectStores() {
  const write = usePermissions(undefined).has('system.integration:write')
  const stores = useStores()
  const envs = useEnvironments()
  const confirm = useConfirm()
  const [editing, setEditing] = useState<{ record?: FileStoreEntry }>()

  const binding = stores.data?.artifacts
  const current = stores.data?.items.find((item) => item.id === binding?.storeId)
  const change = useAction(selectArtifacts, { invalidate: [storeKeys.list], success: L.switched })
  const choose = (next?: FileStoreEntry) => {
    if (!binding) return
    const label = next ? L.activate : L.useInternal
    void confirm({
      title: label + ' · ' + (next?.name ?? L.builtin),
      content: L.switchHint,
      okText: label,
      onOk: () =>
        change.mutateAsync({
          revision: binding.revision,
          storeId: next?.id ?? '',
          storeRevision: next?.revision ?? 0,
        }),
    })
  }
  const test = useAction(testStore, {
    onSuccess: ({ passed, message }, store) =>
      void (passed
        ? toast.success(L.passed + store.name)
        : toast.error(message || (store.envId ? L.failed + store.name : L.artifactFailed))),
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
      title: L.usage,
      width: 126,
      maxWidth: 200,
      render: (_, r) =>
        r.envId
          ? (envs.data?.find((env) => env.id === r.envId)?.name ?? r.envId)
          : r.id === current?.id
            ? L.active
            : L.platform,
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
      width: 182,
      render: (_, r) => (
        <RowActions
          actions={[
            ...(!r.envId
              ? [
                  {
                    key: 'activate',
                    label: current?.id === r.id ? L.useInternal : L.activate,
                    onClick: () => choose(current?.id === r.id ? undefined : r),
                  },
                ]
              : []),
            {
              key: 'test',
              label: C.test,
              disabled: test.isPending,
              disabledReason: C.testing,
              onClick: () => test.mutate(r),
            },
            { key: 'edit', label: C.edit, onClick: () => setEditing({ record: r }) },
            ...(current?.id === r.id
              ? []
              : [{ key: 'delete', label: C.delete, danger: true, onClick: () => askRemove(r) }]),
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
          children: binding && (
            <Hint>
              {L.intro}
              <strong>{current?.name ?? L.builtin}</strong>
            </Hint>
          ),
          updatedAt: stores.dataUpdatedAt || undefined,
          onRefresh: () => void stores.refetch(),
          refreshing: stores.isFetching,
          create: write && { label: L.add, onClick: () => setEditing({}) },
        }}
        rowKey={(r) => r.id}
        columns={columns}
        data={stores.data?.items}
        query={stores}
        empty={{ title: L.empty }}
      />
      {write && editing && (
        <StoreEditor record={editing.record} onClose={() => setEditing(undefined)} />
      )}
    </>
  )
}
