// 当前环境一台主机都没有：说明只看得到这个环境的主机，给出切换到其他环境的入口。
import type { ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown } from 'lucide-react'
import { msg } from '@/i18n'
import { ActionMenu, Button, EmptyState, toast } from '@/kit'
import {
  envKeys,
  selectSessionEnvironment,
  sortEnvironments,
  switchEnvPath,
  useEnvironments,
} from '@/lib/env'
import { useLocation, useNavigate } from '@/lib/router'
import E from '../hostEmpty.json'

const H = msg.assets.hosts
const P = msg.shell.envPanel

export function EmptyEnvironment({ env, create }: { env: string; create?: ReactNode }) {
  const environments = useEnvironments()
  const client = useQueryClient()
  const location = useLocation()
  const navigate = useNavigate()

  const choices = environments.isSuccess ? environments.data : []
  const current = choices.find((e) => e.id === env)
  const others = current ? sortEnvironments(choices.filter((e) => e.id !== env)) : []
  const description = current?.name ? E.current.replace('{name}', () => current.name) : E.unnamed
  const select = (id: string) => {
    void selectSessionEnvironment(id).catch(() => void toast.warning(P.rememberFailed))
    void client.invalidateQueries({ queryKey: envKeys.list })
    void navigate(switchEnvPath(location.pathname, location.search, id, 'assets/hosts'))
  }
  return (
    <EmptyState
      title={H.emptyTitle}
      description={description + (others.length ? E.switch : current ? P.onlyOne : '')}
      action={
        (others.length > 0 || create) && (
          <>
            {others.length > 0 && (
              <ActionMenu
                align="start"
                label={P.title}
                className="max-h-80 overflow-y-auto"
                items={others.map((e) => ({
                  key: e.id,
                  label: e.name,
                  onClick: () => select(e.id),
                }))}
              >
                <Button variant="outline" aria-haspopup="menu">
                  {P.title}
                  <ChevronDown aria-hidden />
                </Button>
              </ActionMenu>
            )}
            {create}
          </>
        )
      }
    />
  )
}
