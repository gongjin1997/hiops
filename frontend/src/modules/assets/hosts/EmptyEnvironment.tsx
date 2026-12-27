// 当前环境一台主机都没有：说明只看得到这个环境的主机，给出切换到其他环境的入口。
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown } from 'lucide-react'
import { msg } from '@/i18n'
import { ActionMenu, Button, EmptyState, ErrorState } from '@/kit'
import { sortEnvironments, useEnvironments } from '@/lib/env'
import { useSwitchEnvironment } from '@/lib/env/selection'
import { assetKeys } from '../api'
import E from '../hostEmpty.json'

const H = msg.assets.hosts
const P = msg.shell.envPanel

export function EmptyEnvironment({ env, onRetry }: { env: string; onRetry: () => void }) {
  const environments = useEnvironments()
  const client = useQueryClient()
  const select = useSwitchEnvironment('assets/hosts')
  // 明细缺失或总数对不上时，不能说这个环境是空的
  const raw = client.getQueryData<{ items?: unknown; total?: number }>(assetKeys.hosts(env))
  if (
    !Array.isArray(raw) &&
    (!Array.isArray(raw?.items) || (raw.total !== undefined && raw.total !== 0))
  )
    return <ErrorState error={new Error(E.incomplete)} onRetry={onRetry} />

  const choices = environments.isSuccess ? environments.data : []
  const current = choices.find((e) => e.id === env)
  const others = current ? sortEnvironments(choices.filter((e) => e.id !== env)) : []
  const description = current?.name ? E.current.replace('{name}', () => current.name) : E.unnamed
  return (
    <EmptyState
      title={H.emptyTitle}
      description={description + (others.length ? E.switch : current ? P.onlyOne : '')}
      action={
        others.length > 0 && (
          <ActionMenu
            align="start"
            label={P.title}
            className="max-h-80 overflow-y-auto"
            items={others.map((e) => ({ key: e.id, label: e.name, onClick: () => select(e.id) }))}
          >
            <Button variant="outline" size="sm" aria-haspopup="menu">
              {P.title}
              <ChevronDown size={14} aria-hidden />
            </Button>
          </ActionMenu>
        )
      }
    />
  )
}
