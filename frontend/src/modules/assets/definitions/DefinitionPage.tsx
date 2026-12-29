import { useState, type ComponentType } from 'react'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  ConfirmProvider,
  type RowActionDef,
  RowActions,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { useMasterData } from '@/lib/query/config'
import { useTopology } from '../api'

export interface DefinitionScope {
  env: string
  canWrite: boolean
  canReadMaster: boolean
}

// 切换环境或权限时一起关闭编辑和确认弹窗。
export function DefinitionPage({
  permission,
  page: Page,
}: {
  permission: string
  page: ComponentType<DefinitionScope>
}) {
  const env = useRequiredEnvId()
  const perms = usePermissions(env)
  const scope = {
    env,
    canWrite: perms.has(permission),
    canReadMaster: perms.has('config.item:read'),
  }
  return (
    <ConfirmProvider key={JSON.stringify(scope)}>
      <Page {...scope} />
    </ConfirmProvider>
  )
}

export function useDefinitionPlaces({ env, canReadMaster }: DefinitionScope) {
  const master = useMasterData(env, canReadMaster)
  const topology = useTopology(env)
  return { master: canReadMaster ? master.data : undefined, topology: topology.data }
}

interface Options<T> {
  labels: {
    cols: { actions: string }
    add: string
    removed: string
    removeTitle: (name: string) => string
    removeBody: string
  }
  remove: (env: string, id: string) => Promise<unknown>
  invalidate: readonly string[]
  extra?: (record: T) => RowActionDef
}

// 分组、进程和区域规则的增删改入口。编辑字段和保存仍由各自的表单负责。
export function useDefinitionEditor<T extends { id: string; name: string }>(
  { env, canWrite }: DefinitionScope,
  { labels, remove, invalidate, extra }: Options<T>,
) {
  const confirm = useConfirm()
  const [editing, setEditing] = useState<T | 'new'>()
  const deletion = useAction((id: string) => remove(env, id), {
    invalidate: [invalidate],
    success: labels.removed,
    errorToast: false,
  })
  const actions: Column<T> = {
    key: 'ops',
    title: labels.cols.actions,
    width: extra ? 132 : 112,
    render: (_, r) => (
      <RowActions
        actions={[
          { key: 'edit', label: msg.common.edit, onClick: () => setEditing(r) },
          ...(extra ? [extra(r)] : []),
          {
            key: 'remove',
            label: msg.common.delete,
            danger: true,
            onClick: () =>
              void confirm({
                title: labels.removeTitle(r.name),
                content: labels.removeBody,
                okText: msg.common.delete,
                danger: true,
                onOk: () => deletion.mutateAsync(r.id),
              }),
          },
        ]}
      />
    ),
  }
  return {
    actions: canWrite && actions,
    add: canWrite && (
      <Button onClick={() => setEditing('new')}>
        <Plus aria-hidden />
        {labels.add}
      </Button>
    ),
    editor:
      canWrite && editing
        ? {
            env,
            record: editing === 'new' ? undefined : editing,
            onClose: () => setEditing(undefined),
          }
        : null,
  }
}
