import type { ManifestRef } from '@/lib/env/product'
// 容器清单的渲染预览：选产品版本和工程参数，由服务端渲染。配置文件和部署模板共用。
import type {
  ManifestPreview as Result,
  ManifestPreviewObject,
  ManifestPreviewSnapshot,
  ManifestPreviewVersion,
} from '@/api/schema'
import type { ReactNode } from 'react'
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import { CodeViewer } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { planHref } from '@/lib/env/product'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { Link } from '@/lib/router'
import {
  manifestKeys,
  previewManifest,
  readPreviewSnapshots,
  readPreviewVersions,
} from './requests'
import L from './messages.json'
import s from './manifests.module.css'
import {
  Button,
  type CandidateLike,
  CopyText,
  DataTable,
  Field,
  FormModal,
  Hint,
  Input,
  LOADED,
  Mono,
  Notice,
  PathText,
  RemoteSelect,
  StatusDot,
} from '@/kit'

const current: CandidateLike = { id: 'current', name: L.current }
const snapshot = (p: ManifestPreviewSnapshot): CandidateLike => ({
  id: p.paramSnapshotId,
  name: L.snapshot + msg.common.titleSep + p.name,
  description: p.paramSnapshotId,
})

const versionLabel = (v: ManifestPreviewVersion) =>
  [v.product, v.version, v.name].filter(Boolean).join(msg.common.titleSep)

export function ManifestPreview({
  env,
  service,
  revisionId,
  sourceVersionId,
  namespace: preset = '',
  before,
  notice,
}: {
  env: string
  service: ManifestRef
  revisionId: string
  /** 修订来自哪个产品版本；默认用它渲染 */
  sourceVersionId?: string
  namespace?: string
  /** 放在最前面的条件，如选修订 */
  before?: ReactNode
  notice?: ReactNode
}) {
  const cluster = useManifestCluster(env)
  const m = msg.config.files.manifests
  const warning = cluster.failedTest
    ? m.clusterFailed
    : cluster.state === 'missing'
      ? m.clusterMissing
      : cluster.state === 'disabled'
        ? m.clusterDisabled
        : ''
  const target = [...manifestKeys.revisions(env, service), 'preview', revisionId] as const
  const [picked, setPicked] = useState<ManifestPreviewVersion>()
  const [params, setParams] = useState(current.id)
  const [namespace, setNamespace] = useState(preset)
  const first = useQuery({
    queryKey: [...target, 'versions'],
    queryFn: ({ signal }) =>
      readPreviewVersions(env, service, { revisionId, q: '', cursor: '' }, signal),
  })
  const version =
    picked ?? first.data?.items.find((v) => !sourceVersionId || v.id === sourceVersionId)
  const render = useAction(
    () =>
      previewManifest(env, service, {
        revisionId,
        versionId: version?.id ?? '',
        paramsRef: params,
        namespace: namespace.trim() || undefined,
      }),
    { errorToast: false },
  )
  const fields = isApiError(render.error) ? render.error.fieldErrors : []
  const errorOf = (name: string) => fields.find((f) => f.field === name)?.message
  // 换了条件，上一次的结果就不对了。
  const change = <T,>(set: (value: T) => void) => {
    return (value: T) => {
      set(value)
      render.reset()
    }
  }
  return (
    <>
      <div className={s.controls}>
        {before}
        <Field label={L.version} required error={errorOf('versionId')}>
          <RemoteSelect<ManifestPreviewVersion>
            aria-label={L.version}
            placeholder={L.versions}
            clearable={false}
            loading={first.isFetching}
            queryKey={[...target, 'versions']}
            fetchPage={(q, cursor, signal) =>
              readPreviewVersions(env, service, { revisionId, q, cursor }, signal)
            }
            itemLabel={versionLabel}
            emptyHint={L.noVersion}
            value={version?.id}
            labels={version && { [version.id]: versionLabel(version) }}
            onChange={(_, item) => {
              if (!item) return
              change(setPicked)(item)
              setParams(current.id)
            }}
          />
        </Field>
        <Field label={L.params} required error={errorOf('paramsRef')}>
          <RemoteSelect
            aria-label={L.params}
            placeholder={L.snapshots}
            clearable={false}
            disabled={!version}
            queryKey={[...target, 'snapshots', version?.id]}
            fetchPage={async (q, cursor, signal) => {
              const query = { revisionId, versionId: version?.id ?? '', q, cursor }
              const page = await readPreviewSnapshots(env, service, query, signal)
              const items = page.items.map(snapshot)
              return { ...page, items: q || cursor ? items : [current, ...items] }
            }}
            value={params}
            labels={{ current: L.current }}
            onChange={(id) => id && change(setParams)(id)}
          />
        </Field>
        <Field label={L.namespace} error={errorOf('namespace')}>
          <Input
            aria-label={L.namespace}
            placeholder={cluster.namespace || L.defaultNamespace}
            maxLength={63}
            value={namespace}
            onChange={(e) => change(setNamespace)(e.target.value)}
          />
        </Field>
        <Button disabled={!version} loading={render.isPending} onClick={() => render.mutate()}>
          {L.render}
        </Button>
      </div>
      <div className={s.scroll}>
        {notice}
        {warning && (
          <Notice
            type="warning"
            action={
              cluster.canManage && (
                <Link to={`/console/admin/environments/${encodeURIComponent(env)}/k8s`}>
                  {m.manageCluster}
                </Link>
              )
            }
          >
            {warning}
          </Notice>
        )}
        {first.error ? (
          <Notice
            type="error"
            action={
              <Button variant="outline" size="sm" onClick={() => void first.refetch()}>
                {msg.common.retry}
              </Button>
            }
          >
            {errorText(first.error)}
          </Notice>
        ) : render.error ? (
          <Failure env={env} error={render.error} versionId={version?.id} />
        ) : render.data ? (
          <Objects data={render.data} />
        ) : (
          <Hint>{L.hint}</Hint>
        )}
      </div>
      {render.data && <Digest data={render.data} />}
    </>
  )
}

type Missing = { name: string; line: number; column: number }

function Failure({ env, error, versionId }: { env: string; error: unknown; versionId?: string }) {
  const missing = (isApiError(error) ? error.details.missingParameters : undefined) as
    Missing[] | undefined
  return (
    <Notice
      type="error"
      action={missing && <Link to={planHref(env, versionId)}>{L.editParams}</Link>}
    >
      {errorText(error)}
      {missing?.map(({ name, line, column }, i) => (
        <div key={i}>
          <Mono>{'${' + name + '}'}</Mono>{' '}
          {L.missing.replace('{line}', String(line)).replace('{column}', String(column))}
        </div>
      ))}
    </Notice>
  )
}

function Objects({ data }: { data: Result }) {
  const spec = Object.entries(data.effectiveSpec)
  const warningOf = (row: ManifestPreviewObject, image: number) =>
    data.warnings.find((w) => data.objects[w.objectIndex] === row && w.imageIndex === image)
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <strong>
          {L.objects} ({data.objects.length})
        </strong>
        {!!spec.length && (
          <span>
            {L.spec} <Mono>{spec.map(([k, v]) => `${k}=${v}`).join(msg.common.titleSep)}</Mono>
          </span>
        )}
      </div>
      {!!data.warnings.length && (
        <Notice type="warning">{L.warnings.replace('{n}', String(data.warnings.length))}</Notice>
      )}
      <DataTable<ManifestPreviewObject>
        variant="inset"
        noFoot
        density="compact"
        ariaLabel={L.objects}
        query={LOADED}
        data={data.objects}
        rowKey={(r) => String(data.objects.indexOf(r))}
        empty={{ title: msg.common.empty }}
        columns={[
          { key: 'kind', title: L.kind, width: 140, dataIndex: 'kind' },
          { key: 'name', title: L.name, width: 180, dataIndex: 'name' },
          { key: 'namespace', title: L.namespace, width: 140, dataIndex: 'namespace' },
          { key: 'replicas', title: L.replicas, width: 88, dataIndex: 'replicas' },
          {
            key: 'images',
            title: L.images,
            render: (_, r) =>
              r.images.length ? (
                <div className={s.images}>
                  {r.images.map((image, i) => {
                    const warning = warningOf(r, i)
                    return (
                      <div key={i} title={warning?.message}>
                        <PathText value={image} />
                        {warning && <StatusDot tone="warning">{L.unmatched}</StatusDot>}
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

function Digest({ data }: { data: Result }) {
  const [open, setOpen] = useState(false)
  const close = () => setOpen(false)
  return (
    <div className={s.digest}>
      <strong>{L.digest}</strong>
      <CopyText value={data.renderDigest} head={24} tail={12} />
      <Button variant="outline" onClick={() => setOpen(true)}>
        {L.yaml}
      </Button>
      <FormModal open={open} title={L.yaml} width={800} readOnly onClose={close} onSubmit={close}>
        <div className="flex h-[50vh] flex-col">
          <CodeViewer value={data.redactedContent} language="yaml" ariaLabel={L.yaml} fill />
        </div>
      </FormModal>
    </div>
  )
}
