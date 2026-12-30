// 环境详情 · 文件收集目录：节点上允许收集的目录。目录含节点上的路径，只有能改环境设置的人看得到。
import { useState } from 'react'
import { Plus } from 'lucide-react'
import type { CollectionDirectory, CollectionDirectoryInput } from '@/api/schema'
import { msg } from '@/i18n'
import { useAction } from '@/lib/query/action'
import { addDirectory, directoryKey, revokeDirectory, useDirectories } from './api'
import D from './directories.json'
import {
  Button,
  type Column,
  DataTable,
  Form,
  FormEditor,
  Hint,
  Input,
  Mono,
  RowActions,
  SectionTitle,
  useConfirm,
} from '@/kit'

export function CollectionDirectories({ env }: { env: string }) {
  const directories = useDirectories(env)
  const confirm = useConfirm()
  const [adding, setAdding] = useState(false)
  const revoke = useAction((row: CollectionDirectory) => revokeDirectory(env, row), {
    invalidate: [directoryKey(env)],
    success: D.revoked,
  })
  const askRevoke = (row: CollectionDirectory) =>
    void confirm({
      title: `${D.revoke} · ${row.name}`,
      content: D.impact,
      okText: D.revoke,
      danger: true,
      onOk: () => revoke.mutateAsync(row),
    })
  const columns: Column<CollectionDirectory>[] = [
    { key: 'name', title: D.name, width: 240, render: (_, r) => r.name },
    { key: 'path', title: D.path, render: (_, r) => <Mono>{r.path}</Mono> },
    {
      key: 'ops',
      title: msg.admin.common.actions,
      width: 120,
      render: (_, r) => (
        <RowActions
          actions={[{ key: 'revoke', label: D.revoke, danger: true, onClick: () => askRevoke(r) }]}
        />
      ),
    },
  ]
  return (
    <>
      <div className="flex flex-col gap-2 px-5 max-md:px-4">
        <SectionTitle topic="repository">{D.title}</SectionTitle>
        <Hint>{D.intro}</Hint>
      </div>
      <DataTable<CollectionDirectory>
        id="admin.collectionDirectories"
        ariaLabel={D.title}
        variant="bare"
        toolbar={{
          updatedAt: directories.dataUpdatedAt || undefined,
          onRefresh: () => void directories.refetch(),
          refreshing: directories.isFetching,
          actions: (
            <Button variant="outline" onClick={() => setAdding(true)}>
              <Plus aria-hidden />
              {D.add}
            </Button>
          ),
        }}
        rowKey={(r) => r.id}
        columns={columns}
        data={directories.data}
        query={directories}
        empty={{ title: D.empty }}
      />
      {adding && <DirectoryEditor env={env} onClose={() => setAdding(false)} />}
    </>
  )
}

function DirectoryEditor({ env, onClose }: { env: string; onClose: () => void }) {
  const [form] = Form.useForm<CollectionDirectoryInput>()
  return (
    <FormEditor
      as="modal"
      title={D.add}
      form={form}
      initial={{ name: '', path: '' }}
      save={({ name, path }) => addDirectory(env, { name: name.trim(), path: path.trim() })}
      submitText={D.add}
      saved={D.created}
      invalidate={[directoryKey(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="name"
        label={D.name}
        rules={[{ required: true, whitespace: true, message: msg.common.fieldRequired(D.name) }]}
      >
        <Input autoFocus placeholder={D.example} maxLength={128} />
      </Form.Item>
      <Form.Item
        name="path"
        label={D.path}
        extra={D.pathHint}
        rules={[{ required: true, whitespace: true, message: msg.common.fieldRequired(D.path) }]}
      >
        <Input placeholder="/var/log/orders" spellCheck={false} />
      </Form.Item>
    </FormEditor>
  )
}
