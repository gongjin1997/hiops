import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useLocation, useMatch, useNavigate } from '@/lib/router'

import type { ManifestPreviewRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { loginUrl } from '@/lib/auth'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import M from '../../stepMessages.json'
import { currentScope, usePreviewScope } from '@/domain/ManifestCandidates/access'
import {
  checkVersion,
  manifestPath,
  snapshotPage,
  sources,
  validTarget,
  versionPage,
  type Page,
  type Request,
  type Snapshot,
  type Sources,
  type Target,
  type Version,
} from '@/domain/ManifestCandidates/catalog'
import { output, problem, type Output, type Problem } from '@/domain/ManifestCandidates/result'
import { ResultView } from './ResultView'
import { SnapshotChoice } from './SnapshotChoice'
import { CandidateSelect } from '@/domain/ManifestCandidates/CandidateSelect'
import X from '@/domain/ManifestCandidates/candidateMessages.json'
import L from '@/domain/ManifestCandidates/messages.json'
import { Button, Field, FormDrawer, Hint, Input, Notice } from '@/kit'

type Props = Target & { namespace: string }

export function RenderPreview(props: Props) {
  const route = useMatch('/console/env/:env/apps/templates/*')
  const permission = route?.params['*'] === 'new' ? 'deploy.template:write' : 'deploy.template:read'
  const scope = usePreviewScope(props.env, permission)
  const location = useLocation()
  if (!scope || route?.params.env !== props.env || !validTarget(props)) return null
  return (
    <Action
      key={JSON.stringify([location.key, scope, props])}
      target={props}
      permission={permission}
      scope={scope}
    />
  )
}

type Phase = 'sources' | 'version' | 'preview'

function Action({
  target,
  permission,
  scope,
}: {
  target: Props
  permission: string
  scope: string
}) {
  const client = useQueryClient()
  const location = useLocation()
  const navigate = useNavigate()
  const [open, setOpen] = useState(false)
  const [catalog, setCatalog] = useState<Sources>()
  const [version, setVersion] = useState<Version>()
  const [snapshots, setSnapshots] = useState<Page<Snapshot>>()
  const [source, setSource] = useState<Snapshot>()
  const [ns, setNs] = useState(target.namespace)
  const [result, setResult] = useState<Output>()
  const [error, setError] = useState<Problem>()
  const [busy, setBusy] = useState<Phase>()
  const request = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => request.current?.abort(), [])

  const authorized = () => currentScope(client, target.env, permission) === scope
  function reset() {
    request.current?.abort()
    request.current = null
    setBusy(undefined)
    setResult(undefined)
    setError(undefined)
  }
  function close() {
    reset()
    setCatalog(undefined)
    setVersion(undefined)
    setSnapshots(undefined)
    setSource(undefined)
    setNs(target.namespace)
    setOpen(false)
  }
  async function run<T>(
    phase: Phase,
    load: (req: Request) => Promise<T>,
    accept: (value: T) => void,
  ) {
    if (!authorized()) return
    reset()
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    const current = () => !signal.aborted && authorized()
    setBusy(phase)
    try {
      const value = await load({ signal, current })
      if (current()) accept(value)
    } catch (e) {
      if (!current()) return
      if (phase === 'preview' && isApiError(e) && e.status === 401) {
        void navigate(loginUrl(location.pathname + location.search), { replace: true })
      }
      if (isApiError(e) && [401, 403, 404].includes(e.status)) reject(e)
      else setError(problem(e))
    } finally {
      if (current()) {
        request.current = null
        setBusy(undefined)
      }
    }
  }
  function reject(reason: unknown) {
    reset()
    setCatalog(undefined)
    setVersion(undefined)
    setSnapshots(undefined)
    setSource(undefined)
    setError(problem(reason))
  }
  function choose(next: Version) {
    setVersion(next)
    setSnapshots(undefined)
    setSource(undefined)
    void run(
      'version',
      async (req) => {
        await checkVersion(target, next, req)
        return snapshotPage(target, next, '', '', req)
      },
      setSnapshots,
    )
  }
  const ref = source?.ref
  const namespace = ns.trim()
  const invalidNs =
    !!namespace && (namespace.length > 63 || !/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(namespace))
  const ready = snapshots && version && ref && source.product === version.product && !invalidNs
  function preview() {
    if (request.current || !ready || !version || !ref) return
    const input: ManifestPreviewRequest = {
      revisionId: target.revisionId,
      versionId: version.id,
      paramsRef: ref,
      ...(namespace ? { namespace } : {}),
    }
    void run(
      'preview',
      async ({ signal }) => {
        const data = await api.post<unknown>(manifestPath(target) + '/preview', input, {
          signal,
          expectedStatus: 200,
          skipAuthRedirect: true,
        })
        return output(data, target, version)
      },
      setResult,
    )
  }
  const field = (name: string) => error?.fields?.[name]
  return (
    <>
      <Button
        variant="outline"
        size="sm"
        onClick={() => {
          if (!authorized() || request.current) return
          setOpen(true)
          void run('sources', (req) => sources(target, req), setCatalog)
        }}
      >
        {L.open}
      </Button>
      {open && (
        <FormDrawer open readOnly title={L.title} onSubmit={close} onClose={close}>
          <div className="flex flex-col gap-4">
            <Notice>{L.notice}</Notice>
            <div className="grid grid-cols-12 gap-x-6 gap-y-5">
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Field label={M.serviceName}>{target.service}</Field>
              </div>
              <div className="col-span-12 min-w-0 lg:col-span-6">
                <Field label={M.manifestRevisionId}>{target.revisionId}</Field>
              </div>
            </div>
            {busy === 'sources' && <Hint>{L.loading}</Hint>}
            {catalog && (
              <>
                <Field label={M.kitVersion} required error={field('versionId')}>
                  <CandidateSelect
                    label={M.kitVersion}
                    placeholder={X.versions}
                    empty={L.versions}
                    noMatch={X.noMatch}
                    busy={busy === 'version'}
                    initial={catalog.versions}
                    value={version}
                    authorized={authorized}
                    choose={choose}
                    reject={reject}
                    option={(v) => ({
                      value: v.id,
                      label: [v.product, v.version, v.name]
                        .filter(Boolean)
                        .join(msg.common.titleSep),
                    })}
                    read={(q, cursor, req) => versionPage(target, catalog.sourceId, q, cursor, req)}
                  />
                </Field>
                <Field label={L.source} required error={field('paramsRef')}>
                  <SnapshotChoice
                    target={target}
                    version={version}
                    initial={snapshots}
                    selected={source}
                    busy={busy === 'version'}
                    authorized={authorized}
                    reject={reject}
                    choose={(choice) => {
                      reset()
                      setSource(choice)
                    }}
                  />
                  {error?.missing?.map((m, i) => (
                    <Hint key={i}>
                      {m.name} · {L.location} {m.line}, {m.column}
                    </Hint>
                  ))}
                </Field>
                <Field label={M.namespace} error={invalidNs ? L.namespace : field('namespace')}>
                  <Input
                    aria-label={M.namespace}
                    placeholder={L.defaultNamespace}
                    value={ns}
                    onChange={(e) => {
                      if (busy === 'preview' || snapshots) reset()
                      setNs(e.target.value)
                    }}
                  />
                </Field>
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    aria-label={L.render}
                    disabled={!ready || !!busy}
                    loading={busy === 'preview'}
                    onClick={preview}
                  >
                    {L.render}
                  </Button>
                  {busy === 'preview' && <Hint>{L.waiting}</Hint>}
                </div>
              </>
            )}
            {error?.message && (
              <Notice
                type="error"
                action={
                  !busy &&
                  (!catalog || (version && !snapshots)) && (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        version && catalog
                          ? choose(version)
                          : void run('sources', (req) => sources(target, req), setCatalog)
                      }
                    >
                      {msg.common.retry}
                    </Button>
                  )
                }
              >
                <span>{error.message}</span>
              </Notice>
            )}
            {result && <ResultView result={result} />}
          </div>
        </FormDrawer>
      )}
    </>
  )
}
