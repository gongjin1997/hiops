import { useNavigate } from '@tanstack/react-router'
import { Select } from '@/components/ui/select'
import { useRouterState } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth'
import { chooseEnv, useEnv } from '@/stores/env'

/** 正在看哪个环境。只有一个环境时不显示。换环境后回到当前菜单的列表：打开着的那一条属于原来的环境 */
export function EnvSelect() {
  const envs = useAuthStore((s) => s.me?.envs) ?? []
  const env = useEnv()
  const navigate = useNavigate()
  const menu = useRouterState({ select: (s) => '/' + s.location.pathname.split('/')[1] })
  if (envs.length < 2) return null
  return (
    <Select
      aria-label="环境"
      className="w-36"
      value={env}
      options={envs.map((e) => ({ value: e.id, label: e.name }))}
      onChange={(id) => {
        if (!id || id === env) return
        chooseEnv(id)
        void navigate({ to: menu })
      }}
    />
  )
}
