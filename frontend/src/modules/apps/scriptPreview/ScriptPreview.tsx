import { useLayoutEffect, useRef, useState } from 'react'
import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { useLocation, useMatch, useNavigate } from '@/lib/router'

import { CodeViewer } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { authKeys, loginUrl, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { appsKeys } from '../api'
import M from '../stepMessages.json'
import {
  currentTarget,
  target,
  verify,
  type Candidates,
  type Selection,
  type Target,
} from './check'
import L from './messages.json'
import { Button, FormDrawer, Hint, Loading, Notice } from '@/kit'

export function ScriptPreview(selection: Selection) {
  const { env } = selection
  const route = useMatch('/console/env/:env/apps/templates/*')
  const location = useLocation()
  const nav = useQuery<Navigation>({ queryKey: authKeys.navigation(env), queryFn: skipToken })
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const scripts = useQuery<Candidates>({ queryKey: appsKeys.scripts(env), queryFn: skipToken })
  const selected = target(selection, nav, envs, me, scripts)
  if (!selected || route?.params.env !== env) return null
  return (
    <Preview
      key={JSON.stringify([location.key, selected])}
      selected={selected}
      selection={selection}
    />
  )
}

type View = 'loading' | { error: string } | { language: 'python' | 'shell'; content: string }

function Preview({ selected, selection }: { selected: Target; selection: Selection }) {
  const [view, setView] = useState<View>()
  const client = useQueryClient()
  const location = useLocation()
  const navigate = useNavigate()
  const request = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => request.current?.abort(), [])
  const close = () => {
    request.current?.abort()
    request.current = null
    setView(undefined)
  }

  async function open() {
    const current = () =>
      JSON.stringify(currentTarget(client, selection)) === JSON.stringify(selected)
    if (request.current || !current()) return
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    setView('loading')
    try {
      const data = await api.get<unknown>(
        envApi(selected.env, '/ops/scripts/' + enc(selected.id)),
        { signal, expectedStatus: 200, skipAuthRedirect: true },
      )
      if (signal.aborted || !current()) return
      const result = await verify(data, selected)
      if (signal.aborted || !current()) return
      setView(
        result === 'unsupported' ? { error: L.unsupported } : (result ?? { error: L.changed }),
      )
    } catch (error) {
      if (signal.aborted || !current()) return
      const status = isApiError(error) ? error.status : undefined
      if (status === 401)
        void navigate(loginUrl(location.pathname + location.search), { replace: true })
      setView({ error: status === 403 ? L.denied : status === 404 ? L.missing : L.failed })
    }
  }

  return (
    <>
      <Button variant="outline" onClick={() => void open()}>
        {msg.common.view}
      </Button>
      {view && (
        <FormDrawer title={L.title} open readOnly onClose={close} onSubmit={close}>
          {view === 'loading' ? (
            <Loading />
          ) : 'error' in view ? (
            <Notice type="error">{view.error}</Notice>
          ) : (
            <div className="flex h-full flex-col gap-3 [overflow-wrap:anywhere]">
              <strong>{selected.name}</strong>
              <Hint>
                {selected.fixed ? L.fixed : L.current}
                {msg.common.titleSep}
                {selected.digest}
              </Hint>
              <CodeViewer
                ariaLabel={M.scriptContent}
                language={view.language}
                value={view.content}
                minHeight={240}
                fill
              />
            </div>
          )}
        </FormDrawer>
      )}
    </>
  )
}
