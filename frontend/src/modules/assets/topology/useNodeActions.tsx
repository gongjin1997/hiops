// 业务节点的操作：左栏的菜单、右栏的标题和下级表用同一份。
import { type ReactNode, useState } from 'react'
import { msg } from '@/i18n'
import { type ActionDef, ConfirmProvider, useConfirm } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import { assetKeys, deleteTopologyNode, type TopologyNode } from '../api'
import { ALL } from '../assetTree'
import type { TreeState } from '../sections/AssetSidebar'
import { AddHosts } from './AddHosts'
import { NodeEditor } from './NodeEditor'

const B = msg.assets.topology.business

type Task =
  | { type: 'add'; parent?: TopologyNode }
  | { type: 'edit'; node: TopologyNode }
  | { type: 'hosts'; node: TopologyNode }

export interface NodeActions {
  canWrite: boolean
  add: (parent?: TopologyNode) => void
  addHosts: (node: TopologyNode) => void
  /** 这个节点能做的操作；不能改的（旧版内嵌的、别的应用的）返回空 */
  of: (node: TopologyNode | undefined) => (ActionDef | false)[]
  dialog: ReactNode
}

export function useNodeActions(state: TreeState): NodeActions {
  const { env, key, select, topology } = state
  const confirm = useConfirm()
  const perms = usePermissions(env)
  const canWrite =
    state.kind === 'business' && !perms.error && perms.has('cmdb.asset:write') && topology.isSuccess
  const [task, setTask] = useState<Task>()
  // 能不能删由服务端在锁内核对，拒绝时原因留在确认框里
  const remove = useAction((node: TopologyNode) => deleteTopologyNode(env, node.id), {
    success: B.removed,
    errorToast: false,
    invalidate: [assetKeys.topology(env)],
    onSuccess: (_, node) => {
      if (state.selected?.business?.id === node.id || key === ALL) select(ALL)
    },
  })
  const close = () => setTask(undefined)

  return {
    canWrite,
    add: (parent) => setTask({ type: 'add', parent }),
    addHosts: (node) => setTask({ type: 'hosts', node }),
    of: (node) =>
      canWrite && node?.editable
        ? [
            { key: 'edit', label: B.edit, onClick: () => setTask({ type: 'edit', node }) },
            node.level !== 'module' && {
              key: 'child',
              label: B.addChild,
              onClick: () => setTask({ type: 'add', parent: node }),
            },
            {
              key: 'hosts',
              label: B.addHosts,
              onClick: () => setTask({ type: 'hosts', node }),
            },
            {
              key: 'remove',
              label: msg.common.delete,
              danger: true,
              onClick: () =>
                void confirm({
                  title: B.removeTitle(node.name),
                  content: B.removeBody,
                  okText: msg.common.delete,
                  danger: true,
                  onOk: () => remove.mutateAsync(node),
                }),
            },
          ]
        : [],
    // 权限被收回时，开着的表单一起撤掉
    dialog: canWrite && task && (
      <ConfirmProvider>
        {task.type === 'hosts' ? (
          <AddHosts env={env} node={task.node} onClose={close} />
        ) : (
          <NodeEditor
            env={env}
            rows={topology.data ?? []}
            record={task.type === 'edit' ? task.node : undefined}
            parent={task.type === 'add' ? task.parent : undefined}
            onSaved={task.type === 'add' ? select : undefined}
            onClose={close}
          />
        )}
      </ConfirmProvider>
    ),
  }
}
