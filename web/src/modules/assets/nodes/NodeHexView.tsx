// 节点的蜂窝视图（DESIGN.md「蜂窝图」）：一格一个节点，按部署目标分组。
import { useMemo, useState } from 'react'
import { HexGrid, HexLegend, hexSizeFor, type HexGroup } from '@/domain/Hex/HexGrid'
import { msg } from '@/i18n'
import { formatTime } from '@/lib/format'
import { type AgentNode, agentStatus } from '../api'
import s from '../assets.module.css'

const A = msg.assets.nodes.agents
const STATES = ['ok', 'err', 'idle']

function health(node: AgentNode): { state: string; why: string } {
  switch (agentStatus(node)) {
    case 'online':
      return { state: 'ok', why: A.why.online(formatTime(node.lastSeen)) }
    case 'disabled':
      return { state: 'idle', why: A.why.disabled }
    case 'registered':
      return { state: 'idle', why: A.why.registered }
    default:
      return {
        state: 'err',
        why: node.lastSeen ? A.why.offline(formatTime(node.lastSeen)) : A.why.offlineNever,
      }
  }
}

export function NodeHexView({
  nodes,
  onOpen,
}: {
  nodes: AgentNode[]
  onOpen: (id: string) => void
}) {
  const [hidden, setHidden] = useState<string[]>([])
  const { counts, groups } = useMemo(() => {
    const counts: Record<string, number> = { ok: 0, err: 0, idle: 0 }
    const groups = new Map<string, HexGroup>()
    for (const node of nodes) {
      const { state, why } = health(node)
      counts[state]!++
      const key = node.environment
      if (!groups.has(key)) groups.set(key, { key, name: key || A.noTarget, items: [] })
      groups.get(key)!.items.push({ id: node.id, state, name: node.name, ip: node.address, why })
    }
    return { counts, groups: [...groups.values()] }
  }, [nodes])
  return (
    <div className={s.hexBody}>
      <HexLegend
        mode="node"
        states={STATES}
        counts={counts}
        hidden={hidden}
        onToggle={(st) =>
          setHidden((p) => (p.includes(st) ? p.filter((x) => x !== st) : [...p, st]))
        }
        labels={A.hexLabels}
      />
      <HexGrid
        mode="node"
        groups={groups}
        labels={A.hexLabels}
        hidden={hidden}
        size={hexSizeFor(nodes.length)}
        unit={A.unit}
        ariaLabel={A.hexAria}
        onOpen={(it) => onOpen(it.id)}
      />
    </div>
  )
}
