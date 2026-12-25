// 受管文件：登记“哪台主机上的哪个路径应该是哪份文件”，再分发、核对。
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
  Tooltip,
  useConfirm,
} from '@/kit'
import { envHref } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import {
  assetKeys,
  deleteSaltFile,
  type SaltBinding,
  type SaltFileRule,
  saveSaltFile,
  useSaltBindings,
  useSaltFiles,
} from '../api'
import { isValidSaltFilePath, isValidSha256 } from '../util'
import MESSAGES from './messages.json'
import { useFileActions } from './Operations'
import { useSaltWrite } from './useSaltWrite'

const F = msg.assets.nodes.salt.files

interface FileForm {
  assetId: string
  source: string
  destination: string
  sha256: string
}

const must = (ok: (v: string) => boolean, message: string) => ({
  required: true,
  validator: (_: unknown, v: string) =>
    ok(v ?? '') ? Promise.resolve() : Promise.reject(new Error(message)),
})

function NewRule({
  env,
  bindings,
  onClose,
}: {
  env: string
  bindings: SaltBinding[]
  onClose: () => void
}) {
  const [form] = Form.useForm<FileForm>()
  return (
    <FormEditor<FileForm>
      title={F.addTitle}
      form={form}
      initial={{}}
      save={(v) =>
        saveSaltFile(env, {
          assetId: v.assetId,
          source: v.source.trim(),
          destination: v.destination.trim(),
          sha256: v.sha256.trim().toLowerCase(),
        })
      }
      submitText={msg.common.save}
      saved={F.saved}
      invalidate={[assetKeys.saltFiles(env)]}
      onClose={onClose}
    >
      <Form.Item name="assetId" label={F.host} extra={F.hostHelp} rules={[{ required: true }]}>
        <Select
          searchable
          options={bindings.map((b) => ({
            value: b.assetId,
            label: `${b.hostName} (${b.minionId})`,
          }))}
        />
      </Form.Item>
      <Form.Item
        name="source"
        label={F.source}
        rules={[must((v) => isValidSaltFilePath(v, 'salt://file/'), F.invalidSource)]}
      >
        <Input placeholder="salt://file/" />
      </Form.Item>
      <Form.Item
        name="destination"
        label={F.destination}
        extra={F.pathHelp}
        rules={[must((v) => isValidSaltFilePath(v, '/opt/hiops/files/'), F.invalidPath)]}
      >
        <Input placeholder="/opt/hiops/files/" />
      </Form.Item>
      <Form.Item
        name="sha256"
        label={F.sha256}
        extra={F.sha256Help}
        rules={[must(isValidSha256, F.invalidSha)]}
      >
        <Input />
      </Form.Item>
    </FormEditor>
  )
}

export function Files({ env }: { env: string }) {
  const confirm = useConfirm()
  const list = useListState()
  const { canWrite, allowed, canReadHosts, canInspect } = useSaltWrite(env)
  const manage = canWrite && canReadHosts
  const files = useSaltFiles(env)
  const bindings = useSaltBindings(env)
  const [adding, setAdding] = useState(false)
  useEffect(() => {
    if (!canWrite) setAdding(false)
  }, [canWrite])

  const bound = useMemo(
    () => new Map((bindings.data ?? []).map((b) => [b.assetId, b])),
    [bindings.data],
  )
  const all = files.error ? [] : (files.data ?? [])
  const q = list.q.toLowerCase()
  const rows = all.filter((r) =>
    [bound.get(r.assetId)?.hostName, r.source, r.destination].some((v) =>
      v?.toLowerCase().includes(q),
    ),
  )
  const actions = useFileActions(
    env,
    all,
    bindings.error ? [] : (bindings.data ?? []),
    manage,
    canInspect,
  )
  const remove = useAction((r: SaltFileRule) => deleteSaltFile(env, r.assetId, r.ruleVersion), {
    invalidate: [assetKeys.saltFiles(env)],
    errorToast: false,
    success: F.removed,
  })

  const columns: Column<SaltFileRule>[] = [
    {
      key: 'host',
      title: F.cols.host,
      width: 140,
      render: (_, r) => {
        const host = bound.get(r.assetId)
        return host ? (
          <KindName
            kind="host"
            to={canReadHosts ? envHref(env, `assets/hosts/${enc(r.assetId)}`) : undefined}
          >
            {host.hostName}
          </KindName>
        ) : (
          <Hint>{F.unmatchedHost}</Hint>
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
      showFrom: 1000,
      render: (_, r) => (
        <span title={r.sha256}>
          <Mono>{r.sha256.slice(0, 12)}</Mono>
        </span>
      ),
    },
  ]
  if (canWrite || canInspect)
    columns.push({
      key: 'ops',
      title: F.cols.actions,
      width: manage && canInspect ? 232 : canInspect || manage ? 140 : 80,
      render: (_, r) => (
        <RowActions
          actions={[
            manage && {
              key: 'dispatch',
              label: MESSAGES.dispatch,
              onClick: () => actions.dispatch(r),
            },
            canInspect && { key: 'check', label: MESSAGES.check, onClick: () => actions.check(r) },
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
                    if (allowed()) await remove.mutateAsync(r)
                  },
                }),
            },
          ]}
        />
      ),
    })
  const noBindings = !bindings.data?.length

  return (
    <>
      <DataTable<SaltFileRule>
        id="assets.saltFiles"
        variant="bare"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: F.search },
          updatedAt: files.dataUpdatedAt || undefined,
          onRefresh: () => void files.refetch(),
          refreshing: files.isFetching,
          actions: (
            <>
              {actions.lookup}
              {canWrite && (
                <Tooltip content={noBindings ? msg.assets.nodes.salt.bindings.empty : undefined}>
                  <Button disabled={noBindings} onClick={() => setAdding(true)}>
                    <Plus aria-hidden />
                    {F.add}
                  </Button>
                </Tooltip>
              )}
            </>
          ),
        }}
        rowKey={(r) => `${r.assetId}:${r.ruleVersion}`}
        columns={columns}
        data={rows}
        query={files}
        empty={{ title: F.empty, description: F.hostHelp }}
        noMatch={list.filtered && { title: F.noMatch, onClear: list.reset }}
      />
      {actions.panels}
      {adding && canWrite && (
        <NewRule env={env} bindings={bindings.data ?? []} onClose={() => setAdding(false)} />
      )}
    </>
  )
}
