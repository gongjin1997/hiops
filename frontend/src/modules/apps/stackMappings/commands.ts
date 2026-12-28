import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from '@/kit'
import { msg } from '@/i18n'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  appsKeys,
  saveTemplateStackOps,
  type RegisteredScriptOption,
  type StackOpsConfig,
  type TemplateParam,
} from '../api'
import { catalog, problem, sameVersion, stackFields } from './model'
import L from './messages.json'

type Props = {
  env: string
  app?: string
  id?: string
  version: string
  parameters: TemplateParam[]
  enabled: boolean
  active: boolean
  nav?: Navigation
  commands: StackOpsConfig['commands']
  checks: StackOpsConfig['statusChecks']
  accept: (data: StackOpsConfig) => void
}
export function useCommands({
  env,
  app,
  id,
  version,
  parameters,
  enabled,
  active,
  nav,
  commands,
  checks,
  accept,
}: Props) {
  const client = useQueryClient()
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const readable =
    !!app && !me.error && nav?.environmentId === env && nav.permissions.includes('ops.record:read')
  const fields = stackFields(parameters)
  const scope = JSON.stringify([
    env,
    app,
    id,
    version,
    fields,
    me.data?.user?.id,
    me.data?.user?.subjectType,
    enabled,
    readable,
  ])
  const queryKey = [...appsKeys.scripts(env), 'commands', scope]
  const list = useQuery({
    queryKey,
    enabled: enabled && active && readable,
    gcTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const response = await api.get<{ items: RegisteredScriptOption[] }>(
        envApi(env, '/ops/scripts'),
        {
          signal,
          expectedStatus: 200,
          get skipAuthRedirect() {
            return signal.aborted
          },
        },
      )
      if (!Array.isArray(response?.items)) throw new Error(L.failed)
      return catalog(response.items, env, app ?? '')
    },
  })
  const scripts = enabled && readable && !list.error ? (list.data ?? []) : []
  const denied = !readable
    ? L.denied
    : list.error
      ? L.failed
      : list.isPending || list.isFetching
        ? msg.common.loading
        : undefined
  const blocked =
    !!commands.length && (!!denied || commands.some((cmd) => !!problem(cmd, scripts, fields)))
  const epoch = useMemo(() => ({ scope }), [scope])
  const [saving, setSaving] = useState<object>()
  const [failure, setFailure] = useState<{ epoch: object; message: string }>()
  const busy = useRef(false)
  const current = useRef<object | undefined>(undefined)
  useLayoutEffect(() => {
    current.current = epoch
    busy.current = false
    return () => {
      current.current = undefined
    }
  }, [epoch])
  const valid = () => {
    const grant = client.getQueryState<Navigation>(authKeys.navigation(env))
    const choices = client.getQueryState(queryKey)
    return (
      enabled &&
      current.current &&
      !grant?.error &&
      grant?.data === nav &&
      client.getQueryData(authKeys.me) === me.data &&
      (!commands.length ||
        (choices?.data === scripts && !choices?.error && choices?.fetchStatus === 'idle'))
    )
  }
  const save = async () => {
    if (!id || !version || !active || busy.current || blocked || !valid()) return
    const token = current.current
    setFailure(undefined)
    setSaving(epoch)
    busy.current = true
    try {
      const result = await saveTemplateStackOps(env, id, version, {
        templateVersion: version,
        commands,
        statusChecks: checks,
      })
      if (token !== current.current) return
      if (!sameVersion(result, id, version)) {
        setFailure({ epoch, message: L.savedError })
        return
      }
      accept(result)
      void toast.success(msg.apps.editor.ops.savedOps)
      void client.invalidateQueries({ queryKey: appsKeys.templateStackOps(env, id, version) })
    } catch (cause) {
      if (token !== current.current) return
      setFailure({
        epoch,
        message: isApiError(cause) && cause.status === 422 ? L.rejected : L.savedError,
      })
      if (isApiError(cause) && [403, 404].includes(cause.status)) {
        void client.invalidateQueries({ queryKey: authKeys.navigation(env) })
      }
    } finally {
      if (token === current.current) {
        busy.current = false
        setSaving(undefined)
      }
    }
  }
  return {
    scripts,
    fields,
    blocked,
    denied,
    scope,
    valid,
    save,
    pending: saving === epoch,
    error: failure?.epoch === epoch ? failure.message : undefined,
    retry: list.isError ? list.refetch : undefined,
  }
}
