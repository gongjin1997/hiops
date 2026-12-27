import { useEffect, useRef } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useLocation, useNavigate, useNavigationType } from '@/lib/router'
import { msg } from '@/i18n'
import { toast } from '@/kit/feedback/toast'
import { envHref, envKeys, selectSessionEnvironment, switchEnvPath } from './index'

/** 选择时只发起导航。用户继续编辑、路由未完成时，会话偏好保持不变。 */
export function useSwitchEnvironment(listPath: string | null, platform = false) {
  const navigate = useNavigate()
  const { pathname, search } = useLocation()
  return (id: string) => {
    const to = platform ? envHref(id, 'home') : switchEnvPath(pathname, search, id, listPath)
    void navigate(to, { state: { selectedEnvironment: id } })
  }
}

/** 只记录用户这次明确选中的环境。直接链接、替换地址和历史回放都不会修改会话。 */
export function SessionEnvironmentSelection() {
  const { key, pathname, state } = useLocation()
  const action = useNavigationType()
  const client = useQueryClient()
  const last = useRef('')
  const { mutate } = useMutation({
    // 连续切换按实际到达顺序写入，防止较早的响应最后生效。
    scope: { id: 'session-environment' },
    mutationFn: selectSessionEnvironment,
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: envKeys.list })
    },
    onError: () => void toast.warning(msg.shell.envPanel.rememberFailed),
  })
  const selected: unknown = state?.selectedEnvironment
  useEffect(() => {
    if (action !== 'PUSH' || key === last.current || typeof selected !== 'string' || !selected)
      return
    if (!pathname.startsWith(envHref(selected) + '/')) return
    last.current = key
    mutate(selected)
  }, [action, key, selected, pathname, mutate])
  return null
}
