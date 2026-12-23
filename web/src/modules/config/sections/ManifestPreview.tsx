import { useLayoutEffect, useRef, useState } from 'react'
import { Link } from '@/lib/router'

import { cn } from '@/lib/utils'
import type { ManifestPreview, ManifestPreviewRequest } from '@/api/schema'
import { CodeViewer } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import { k8sManifestApi, type K8sManifestRevision } from '../api'
import { CandidateSelect } from '@/domain/ManifestCandidates/CandidateSelect'
import { usePreviewScope } from '@/domain/ManifestCandidates/access'
import {
  checkVersion,
  InvalidSource,
  snapshotPage,
  validTarget,
  versionPage,
} from '@/domain/ManifestCandidates/catalog'
import { output, problem } from '@/domain/ManifestCandidates/result'
import X from '@/domain/ManifestCandidates/candidateMessages.json'
import { usePreviewChoices, verifySnapshot } from '../manifestChoices/preview'
import P from '../manifestMessages.json'
import s from './manifestPreview.module.css'
import {
  Button,
  CopyText,
  DataTable,
  FormModal,
  Input,
  LOADED,
  Mono,
  Notice,
  PathText,
  Select,
  StatusDot,
} from '@/kit'

const M = msg.config.files.manifests

interface PreviewProps {
  env: string
  revision: K8sManifestRevision
  revisions: K8sManifestRevision[]
  onSelect: (r: K8sManifestRevision) => void
  namespace: string
  failedTest: boolean
}

export function ManifestPreviewPane(props: PreviewProps) {
  const { env, revision } = props
  const scope = usePreviewScope(env, 'config.file:read')
  const target = { env, service: revision.serviceName, revisionId: revision.id }
  if (!scope) return <Notice type="warning">{M.noPreview}</Notice>
  if (!validTarget(target) || revision.envId !== env)
    return <Notice type="warning">{P.blocked}</Notice>
  if (revision.status !== 'active' && revision.status !== 'superseded') {
    const active = props.revisions.find(
      (r) => r.status === 'active' && r.envId === env && r.serviceName === revision.serviceName,
    )
    return (
      <Notice
        type="warning"
        action={
          active && (
            <Button variant="outline" onClick={() => props.onSelect(active)}>
              {msg.config.files.backCurrent}
            </Button>
          )
        }
      >
        {P.notAdopted}
      </Notice>
    )
  }
  return (
    <Preview
      key={JSON.stringify([scope, target, revision.sourceVersionId])}
      {...props}
      scope={scope}
    />
  )
}

function Preview({
  env,
  revision,
  revisions,
  onSelect,
  namespace,
  failedTest,
  scope,
}: PreviewProps & { scope: string }) {
  const [ns, setNS] = useState('')
  const target = { env, service: revision.serviceName, revisionId: revision.id }
  const choices = usePreviewChoices(scope, target, revision.sourceVersionId)
  const { version, params, versions, snapshots, authorized, reject } = choices
  const [result, setResult] = useState<ManifestPreview>()
  const [error, setError] = useState<unknown>()
  const [running, setRunning] = useState(false)
  const controller = useRef<AbortController | null>(null)
  const controls = useRef<HTMLDivElement>(null)
  const ready = !!version && !!params && !!snapshots && !choices.error && !choices.loading
  const signature = JSON.stringify([
    version?.id,
    params?.ref,
    ns,
    namespace,
    ready,
    choices.attempt,
  ])
  useLayoutEffect(() => {
    setResult(undefined)
    setError(undefined)
    setRunning(false)
    return () => controller.current?.abort()
  }, [signature])
  const run = async () => {
    if (!ready || !authorized() || running) return
    controller.current?.abort()
    const c = new AbortController()
    controller.current = c
    const req = choices.request(c.signal)
    setRunning(true)
    setResult(undefined)
    setError(undefined)
    const input: ManifestPreviewRequest = {
      revisionId: revision.id,
      versionId: version.id,
      paramsRef: params.ref,
      ...(ns.trim() && { namespace: ns.trim() }),
    }
    try {
      await checkVersion(target, version, req)
      await verifySnapshot(target, version, params, req)
      if (!req.current()) return
      const data = await k8sManifestApi.preview(env, revision.serviceName, input, c.signal)
      if (!req.current()) return
      if (!/^[0-9a-f]{64}$/.test(data?.renderDigest)) throw new Error(M.invalidResult)
      output(data, target, version)
      if (
        typeof data.redactedContent !== 'string' ||
        data.warnings.some((w) => !w || typeof w.message !== 'string')
      )
        throw new Error(M.invalidResult)
      setResult(data)
    } catch (e) {
      if (!req.current()) return
      if (e instanceof InvalidSource || (isApiError(e) && [401, 403, 404].includes(e.status)))
        reject(e)
      else setError(e)
    } finally {
      if (req.current()) setRunning(false)
    }
  }

  const errors = isApiError(error) && error.status === 422 ? problem(error) : undefined
  const fieldStatus = (field: string) => (errors?.fields?.[field] ? 'error' : undefined)
  useLayoutEffect(() => {
    if (!isApiError(error) || error.status !== 422) return
    const first = error.fieldErrors.find((f) =>
      ['namespace', 'paramsRef', 'versionId', 'revisionId'].includes(f.field),
    )
    const field = first?.field ?? (errors?.missing?.length ? 'paramsRef' : undefined)
    if (field)
      controls.current
        ?.querySelector<HTMLInputElement>('[data-field="' + field + '"] input')
        ?.focus()
  }, [error, errors?.missing?.length])

  return (
    <>
      <div className={s.controls} ref={controls}>
        <label data-field="revisionId">
          {M.revision}
          <Select
            aria-label={M.revision}
            value={revision.id}
            aria-invalid={
              !!(isApiError(error) && error.fieldErrors.some((f) => f.field === 'revisionId'))
            }
            options={revisions
              .filter(
                (r) =>
                  r.envId === env &&
                  r.serviceName === revision.serviceName &&
                  (r.status === 'active' || r.status === 'superseded'),
              )
              .map((r) => ({
                value: r.id,
                label: M.revLabel(r.revision) + ' · ' + M.status[r.status],
              }))}
            onChange={(id) => {
              const r = revisions.find((item) => item.id === id)
              if (r) onSelect(r)
            }}
          />
        </label>
        <label data-field="versionId">
          {M.version}
          {versions && !choices.error ? (
            <CandidateSelect
              key={choices.attempt}
              label={M.version}
              initial={versions}
              value={version}
              placeholder={X.versions}
              empty={M.noVersion}
              noMatch={X.noMatch}
              option={(v) => ({
                value: v.id,
                label: [v.product, v.version, v.name].filter(Boolean).join(msg.common.titleSep),
              })}
              read={(q, cursor, req) =>
                versionPage(target, revision.sourceVersionId, q, cursor, req)
              }
              authorized={authorized}
              reject={reject}
              choose={choices.chooseVersion}
            />
          ) : (
            <Select
              disabled
              aria-label={M.version}
              loading={choices.loading}
              placeholder={M.chooseVersion}
            />
          )}
        </label>
        <label data-field="paramsRef">
          {M.parameters}
          {version && snapshots && !choices.error ? (
            <CandidateSelect
              key={version.id}
              label={M.parameters}
              initial={snapshots}
              value={params}
              fixed={choices.fixed}
              placeholder={X.snapshots}
              empty={X.noSnapshots}
              noMatch={X.noSnapshots}
              option={(p) => ({
                value: p.ref,
                label: p.ref === 'current' ? M.current : M.snapshot(p.name) + ' · ' + p.ref,
              })}
              read={(q, cursor, req) => snapshotPage(target, version, q, cursor, req)}
              authorized={authorized}
              reject={reject}
              choose={choices.chooseSnapshot}
            />
          ) : (
            <Select
              disabled
              aria-label={M.parameters}
              loading={choices.loading}
              placeholder={M.parameters}
            />
          )}
        </label>
        <label data-field="namespace">
          {M.namespace}
          <Input
            aria-label={M.namespace}
            value={ns}
            placeholder={namespace || M.namespaceDefault}
            maxLength={63}
            aria-invalid={fieldStatus('namespace') === 'error'}
            onChange={(e) => setNS(e.target.value)}
          />
        </label>
        <Button
          aria-label={M.previewStart}
          loading={running}
          disabled={!ready}
          onClick={() => void run()}
        >
          {M.previewStart}
        </Button>
      </div>
      <div className={s.scroll}>
        {failedTest && <Notice type="warning">{M.clusterFailed}</Notice>}
        {choices.error ? (
          <Notice
            type="warning"
            action={
              <Button variant="outline" onClick={choices.retry}>
                {P.reload}
              </Button>
            }
          >
            {problem(choices.error).message || P.unconfirmed}
          </Notice>
        ) : !choices.loading && !versions?.items.length ? (
          <Notice>{M.noVersion}</Notice>
        ) : error ? (
          <PreviewError env={env} error={error} />
        ) : result && ready ? (
          <Objects data={result} />
        ) : (
          <div role="status" className="text-muted-foreground">
            {running ? M.previewBusy : M.previewHint}
          </div>
        )}
      </div>
      {result && ready && <Digest data={result} />}
    </>
  )
}

function PreviewError({ env, error }: { env: string; error: unknown }) {
  const info = problem(error)
  const missing = info.missing ?? []
  return (
    <Notice
      type="error"
      action={
        missing.length > 0 && <Link to={envHref(env, 'delivery/params')}>{M.editParameters}</Link>
      }
    >
      {error instanceof Error && error.message === M.invalidResult
        ? M.invalidResult
        : [info.message, ...Object.values(info.fields ?? {})].filter(Boolean).join(' ')}
      {missing.map(({ name, line, column }, index) => (
        <div key={index}>
          <strong className="text-destructive">
            <Mono>{'${' + name + '}'}</Mono>
          </strong>{' '}
          · {M.missing(line, column)}
        </div>
      ))}
    </Notice>
  )
}

type ObjectRow = ManifestPreview['objects'][number] & { index: number }

function Objects({ data }: { data: ManifestPreview }) {
  const spec = Object.entries(data.effectiveSpec ?? {}).filter(([, v]) => typeof v === 'string')
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <strong>{M.objectCount(data.objects.length)}</strong>
        {!!spec.length && (
          <span>
            {M.spec} <Mono>{spec.map(([k, v]) => `${k}=${v}`).join(' · ')}</Mono>
          </span>
        )}
      </div>
      {!!data.warnings.length && (
        <Notice type="warning">{M.warningCount(data.warnings.length)}</Notice>
      )}
      <DataTable<ObjectRow>
        variant="inset"
        noFoot
        density="compact"
        ariaLabel={M.objectCount(data.objects.length)}
        query={LOADED}
        data={data.objects.map((obj, index) => ({ ...obj, index }))}
        rowKey={(r) => String(r.index)}
        empty={{ title: M.objectCount(0) }}
        columns={[
          { key: 'kind', title: M.kind, width: 140, render: (_, r) => r.kind },
          {
            key: 'name',
            title: M.objectName,
            width: 180,
            ellipsis: true,
            render: (_, r) => r.name,
          },
          {
            key: 'namespace',
            title: M.namespace,
            width: 140,
            ellipsis: true,
            render: (_, r) => r.namespace || msg.common.empty,
          },
          {
            key: 'replicas',
            title: M.replicas,
            width: 88,
            render: (_, r) => r.replicas ?? msg.common.empty,
          },
          {
            key: 'images',
            title: M.images,
            render: (_, r) =>
              r.images.length ? (
                <div className={cn('flex gap-2', s.imageList)}>
                  {r.images.map((image, i) => {
                    const warning = data.warnings.find(
                      (w) => w.objectIndex === r.index && w.imageIndex === i,
                    )
                    return (
                      <div
                        className="flex items-center gap-2"
                        key={i}
                        title={warning?.message ?? image}
                      >
                        <PathText value={image} />
                        {warning && (
                          <StatusDot tone="warning">
                            {warning.code === 'IMAGE_ARTIFACT_UNMATCHED'
                              ? M.unmatched
                              : warning.message}
                          </StatusDot>
                        )}
                      </div>
                    )
                  })}
                </div>
              ) : (
                msg.common.empty
              ),
          },
        ]}
      />
    </>
  )
}

function Digest({ data }: { data: ManifestPreview }) {
  const [open, setOpen] = useState(false)
  return (
    <div className={s.digest}>
      <strong>{M.digest}</strong>
      <CopyText value={data.renderDigest} head={24} tail={12} />
      <Button variant="outline" onClick={() => setOpen(true)}>
        {M.yaml}
      </Button>
      <FormModal
        open={open}
        title={M.yaml}
        width={800}
        readOnly
        onClose={() => setOpen(false)}
        onSubmit={() => setOpen(false)}
      >
        <div className="flex h-[50vh] flex-col">
          <CodeViewer value={data.redactedContent} language="yaml" ariaLabel={M.yaml} fill />
        </div>
      </FormModal>
    </div>
  )
}
