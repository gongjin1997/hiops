// 节点的操作：列表的行内菜单和详情的左栏用同一份。
import { type ReactNode, useState } from 'react'
import { msg } from '@/i18n'
import { type ActionDef, Button, Modal, OneTimeSecret, useConfirm } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import { type AgentNode, assetKeys, disableNode, rotateNode, rotateScriptKey } from '../api'

const A = msg.assets.nodes.agents

export function useAgentActions(env: string): {
  canWrite: boolean
  of: (node: AgentNode) => ActionDef[]
  dialog: ReactNode
} {
  const confirm = useConfirm()
  const canWrite = usePermissions(env).has('node.agent:write')
  const [issued, setIssued] = useState<{ name: string; token: string }>()

  // 停用的主机不能执行，启停也影响主机资产里的通道状态，所以两边一起刷新
  const invalidate = [assetKeys.nodes(env), assetKeys.hosts(env)]
  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate,
    errorToast: false,
    onSuccess: (res) => setIssued({ name: res.name, token: res.token }),
  })
  const rotateKey = useAction((id: string) => rotateScriptKey(env, id), {
    errorToast: false,
    success: (res) => A.scriptKeyDone(res.keyVersion),
  })
  const disable = useAction((id: string) => disableNode(env, id), {
    invalidate,
    errorToast: false,
    success: A.disabled,
  })

  return {
    canWrite,
    of(node) {
      if (!canWrite) return []
      if (node.disabledAt)
        return [
          {
            key: 'enable',
            label: A.enable,
            onClick: () =>
              void confirm({
                title: A.enableTitle(node.name),
                content: A.enableBody,
                okText: A.enable,
                warning: true,
                onOk: () => rotate.mutateAsync(node.id),
              }),
          },
        ]
      return [
        {
          key: 'rotate',
          label: A.rotate,
          onClick: () =>
            void confirm({
              title: A.rotateTitle(node.name),
              content: A.rotateBody,
              okText: A.rotateOk,
              warning: true,
              onOk: () => rotate.mutateAsync(node.id),
            }),
        },
        {
          key: 'script-key',
          label: A.scriptKey,
          onClick: () =>
            void confirm({
              title: A.scriptKeyTitle(node.name),
              content: A.scriptKeyBody,
              okText: A.scriptKeyOk,
              warning: true,
              onOk: () => rotateKey.mutateAsync(node.id),
            }),
        },
        {
          key: 'disable',
          label: A.disable,
          danger: true,
          onClick: () =>
            void confirm({
              title: A.disableTitle(node.name),
              content: A.disableBody,
              okText: A.disable,
              danger: true,
              onOk: () => disable.mutateAsync(node.id),
            }),
        },
      ]
    },
    dialog: issued && (
      <Modal
        open
        width={520}
        title={A.rotatedTitle(issued.name)}
        onClose={() => setIssued(undefined)}
        footer={<Button onClick={() => setIssued(undefined)}>{msg.common.close}</Button>}
      >
        <OneTimeSecret
          secret={issued.token}
          warning={A.rotatedWarning}
          filename="agent-token.txt"
        />
      </Modal>
    ),
  }
}
