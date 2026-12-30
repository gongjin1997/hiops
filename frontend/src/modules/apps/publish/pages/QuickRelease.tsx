import { validSegment } from '@/lib/request/identifiers'
import { useIntent } from '../../intent'
// 快速发布只负责选定制品、配置修订和节点，受理后打开部署记录的安装详情。
import { useLayoutEffect, useRef, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { ApplicationSelect } from '@/domain/ApplicationSelect/ApplicationSelect'
import { useApplicationCheck, type Selection } from '@/domain/ApplicationSelect/api'
import { envApi, envHref, productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { errorText, useAction } from '@/lib/query/action'
import { api, enc } from '@/lib/request/client'
import { appsKeys } from '../../api'
import { validReleaseName } from '../util'
import { type ReleaseCreateRequest, type ReleaseRecord } from '../api'

import type { Access } from '../catalog/access'
import { useQueryClient } from '@tanstack/react-query'
import { warehousePackages } from '@/domain/RepositoryFiles/catalog'
import { PackageUploadDrawer } from '@/domain/RepositoryFiles/PackageUploadDrawer'
import { check, formatName, useCatalog, verifyRelease } from '../catalog/data'
import { ownerLabel } from '../catalog/ownership'
import L from '../catalog/messages.json'
import { NodePicker } from '../nodeSelection/Picker'
import T from '../nodeSelection/text.json'
import { MaintenanceNotice, maintenanceNames } from '@/domain/HostPicker/Maintenance'
import {
  Button,
  Form,
  FormDrawer,
  Input,
  Notice,
  NumberInput,
  Select,
  toast,
  useConfirm,
  useDraftChanges,
} from '@/kit'
import rs from '../release.module.css'
import { MAX_RELEASE_NODES } from '../nodeLimit'

const R = msg.release.releases

interface ReleaseFormValues {
  name?: string
  application: Selection
  artifactId: string
  configId?: string
  configVersionId?: string
  nodeIds: string[]
  maxConcurrentDownloads?: number
  maxConcurrentInstalls?: number
}

export function QuickRelease({ s }: { s: Access }) {
  const { env } = s
  const client = useQueryClient()
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const confirm = useConfirm()
  const [createOpen, setCreateOpen] = useState(false)
  const draft = useDraftChanges(createOpen)
  const [form] = Form.useForm<ReleaseFormValues>()
  const pickedConfigId = Form.useWatch('configId', form)

  const pickedApplication = Form.useWatch('application', form)
  const pickedArtifact = Form.useWatch('artifactId', form)
  const [chooser, setChooser] = useState(false)
  const [upload, setUpload] = useState(false)
  const catalog = useCatalog(s, createOpen, pickedApplication?.id, pickedConfigId)
  const { a: artifacts, n: nodes } = catalog
  const targetArtifact = !artifacts.error && artifacts.data?.find((a) => a.id === pickedArtifact)
  const [outdated, setOutdated] = useState(false)
  const canPick =
    !outdated && !!pickedApplication && !!targetArtifact && !catalog.failed && !catalog.busy
  const checkApplication = useApplicationCheck(env, createOpen && s.create)
  const request = useRef<AbortController | null>(null)
  const intent = useIntent()
  useLayoutEffect(() => {
    const controller = new AbortController()
    request.current = controller
    return () => controller.abort()
  }, [createOpen])
  const submitRelease = useAction(
    async (v: ReleaseFormValues) => {
      const signal = request.current?.signal
      if (
        !signal ||
        !createOpen ||
        !s.create ||
        !v.nodeIds.length ||
        v.nodeIds.join('\0') !== form.getFieldValue('nodeIds')?.join('\0') ||
        catalog.busy ||
        catalog.failed ||
        v.configId !== catalog.chosen?.id ||
        (!!v.configId && !v.configVersionId) ||
        (!!v.configVersionId &&
          !catalog.chosen?.versions.some((r) => r.versionId === v.configVersionId))
      )
        throw new Error(L.invalid)
      check(s, signal)
      await checkApplication(v.application)
      const selected = artifacts.data?.find((r) => r.id === v.artifactId)
      const payload: ReleaseCreateRequest = {
        ...(selected?.packageFormat ? { packageFormat: selected.packageFormat } : {}),
        ...(v.name?.trim() ? { name: v.name.trim() } : {}),
        application: v.application.id,
        artifactId: v.artifactId,
        ...(v.configVersionId ? { configVersionId: v.configVersionId } : {}),
        nodeIds: v.nodeIds,
        maxConcurrentDownloads: v.maxConcurrentDownloads || undefined,
        maxConcurrentInstalls: v.maxConcurrentInstalls || undefined,
        confirmEnvironment: prod.confirmEnvironment,
      }
      try {
        await verifyRelease(s, payload, catalog.chosen, selected, signal, nodes.data)
      } catch (err) {
        if (!signal.aborted && s.current()) {
          setOutdated(true)
          form.setFieldValue('nodeIds', [])
        }
        throw err
      }
      check(s, signal)
      const result = await api.post<ReleaseRecord>(envApi(env, '/releases'), payload, {
        signal,
        idempotencyKey: intent.key(env, payload),
      })
      check(s, signal)
      if (
        !validSegment(result?.id) ||
        result.projectId !== env ||
        result.artifactId !== v.artifactId ||
        (!!v.configVersionId && result.configVersionId !== v.configVersionId) ||
        result.application !== payload.application
      )
        throw new Error(L.unknown)
      return result
    },
    {
      form,
      fieldMap: (field) => {
        if (field === 'packageFormat') return 'artifactId'
        if (field === 'configVersionId' && !form.getFieldValue('configId')) return 'configId'
        return undefined
      },
      errorToast: false,
      invalidate: [appsKeys.records(env)],
      success: R.created,
      onSuccess: (created) => {
        if (!s.current() || request.current?.signal.aborted) return
        setCreateOpen(false)
        form.resetFields()
        navigate(envHref(env, `apps/records/releases/${enc(created.id)}`))
      },
    },
  )

  const pickedNodes = Form.useWatch('nodeIds', form)
  const maintaining = maintenanceNames(nodes.data, pickedNodes)

  const handleSubmit = (values: ReleaseFormValues) => {
    if (submitRelease.isPending) return
    const maintenance = maintenanceNames(nodes.data, values.nodeIds)
    if (prod.isProd || maintenance.length > 0) {
      // 确认框的输入框仍能收到回车。同一次确认只创建一个发布请求，失败后允许重试。
      let pending: Promise<ReleaseRecord> | undefined
      void confirm({
        title: prod.isProd
          ? R.prodConfirmTitle(values.name?.trim() || values.application.id)
          : R.maintenanceTitle,
        content: (
          <div className="flex flex-col gap-3">
            {prod.isProd && <div>{R.prodConfirmBody}</div>}
            <MaintenanceNotice names={maintenance} />
          </div>
        ),
        warning: !prod.isProd,
        okText: R.submit,
        ...prod.confirmProps,
        onOk: () => {
          pending ??= submitRelease.mutateAsync(values).finally(() => {
            pending = undefined
          })
          return pending
        },
      })
      return
    }
    submitRelease.mutate(values)
  }

  return (
    <>
      <Button
        variant="outline"
        onClick={() => {
          intent.reset()
          setChooser(false)
          setOutdated(false)
          form.resetFields()
          submitRelease.reset()
          setCreateOpen(true)
        }}
      >
        {R.create}
      </Button>
      <FormDrawer
        open={createOpen}
        dirty={draft.dirty}
        title={R.createTitle}
        size={720}
        submitText={R.submit}
        submitting={submitRelease.isPending}
        error={submitRelease.isError ? errorText(submitRelease.error) : undefined}
        onClose={() => {
          if (!submitRelease.isPending) setCreateOpen(false)
        }}
        onSubmit={() => {
          if (!catalog.failed && !catalog.busy && !upload && !chooser) form.submit()
        }}
      >
        <Form
          form={form}
          disabled={submitRelease.isPending}
          onFinish={handleSubmit}
          onValuesChange={(changed) => {
            draft.markDirty()
            if ('application' in changed) {
              setOutdated(false)
              setChooser(false)
              form.setFields([
                { name: 'configId', value: undefined, errors: [] },
                { name: 'configVersionId', value: undefined, errors: [] },
                { name: 'nodeIds', value: [], errors: [] },
              ])
            }
            if ('artifactId' in changed)
              form.setFields([{ name: 'nodeIds', value: [], errors: [] }])
          }}
          scrollToFirstError={{ focus: true }}
        >
          <div className={rs.formNotices}>
            {catalog.failed && (
              <Notice
                type="error"
                action={
                  <Button
                    variant="outline"
                    onClick={() => {
                      setOutdated(false)
                      form.setFieldsValue({
                        artifactId: undefined,
                        configId: undefined,
                        configVersionId: undefined,
                        nodeIds: [],
                      })
                      void artifacts.refetch()
                      void catalog.c.refetch()
                      if (pickedApplication) void nodes.refetch()
                    }}
                  >
                    {L.retry}
                  </Button>
                }
              >
                {nodes.error ? T.failed : L.read}
              </Notice>
            )}
            {outdated && <Notice type="warning">{T.stale}</Notice>}
            {catalog.busy && <Notice>{L.busy}</Notice>}
            {!catalog.busy &&
              !catalog.failed &&
              (!artifacts.data?.length || (pickedApplication && !nodes.data?.length)) && (
                <Notice type="warning">{L.missing}</Notice>
              )}
          </div>
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <ApplicationSelect env={env} />
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="name"
                label={R.name}
                rules={[
                  {
                    validator: (_, v?: string) =>
                      validReleaseName(v) ? Promise.resolve() : Promise.reject(R.nameInvalid),
                  },
                ]}
              >
                <Input placeholder={R.nameHint} />
              </Form.Item>
            </div>
          </div>
          <Form.Item
            name="artifactId"
            label={R.artifact}
            extra={
              s.upload && (
                <Button
                  variant="link"
                  disabled={submitRelease.isPending || catalog.failed}
                  onClick={() => setUpload(true)}
                >
                  {L.upload}
                </Button>
              )
            }
            rules={[{ required: true }]}
          >
            <Select
              searchable
              disabled={artifacts.isFetching || artifacts.isError || submitRelease.isPending}
              options={(artifacts.error ? [] : (artifacts.data ?? [])).map((a) => ({
                value: a.id,
                label: [
                  a.name,
                  a.version,
                  a.fromVersion && L.delivery,
                  a.fromVersion && a.filename,
                  formatName(a.packageFormat),
                ]
                  .filter(Boolean)
                  .join(' · '),
              }))}
            />
          </Form.Item>
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item name="configId" label={R.config} extra={R.configHint}>
                <Select
                  searchable
                  clearable
                  onChange={() =>
                    form.setFields([{ name: 'configVersionId', value: undefined, errors: [] }])
                  }
                  disabled={!pickedApplication || submitRelease.isPending || catalog.c.isFetching}
                  options={catalog.visible.map((c) => ({
                    value: c.id,
                    label: [c.name, ownerLabel(c)].join(' · '),
                  }))}
                />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item
                name="configVersionId"
                label={R.configVersion}
                dependencies={['configId']}
                rules={[({ getFieldValue }) => ({ required: !!getFieldValue('configId') })]}
              >
                <Select
                  disabled={!catalog.chosen || submitRelease.isPending}
                  options={(catalog.chosen?.versions ?? []).map((cv) => ({
                    value: cv.versionId,
                    label: `v${cv.version}`,
                  }))}
                />
              </Form.Item>
            </div>
          </div>
          <Form.Item
            name="nodeIds"
            label={R.nodes}
            rules={[
              { required: true, type: 'array', min: 1, max: MAX_RELEASE_NODES, message: T.limit },
            ]}
            extra={
              <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
                <Button
                  variant="link"
                  disabled={!canPick || submitRelease.isPending}
                  onClick={() => setChooser(true)}
                >
                  {T.choose}
                </Button>
                <Button
                  variant="link"
                  disabled={!pickedApplication || submitRelease.isPending || nodes.isFetching}
                  onClick={() => {
                    form.setFieldValue('nodeIds', [])
                    setOutdated(false)
                    void nodes.refetch()
                  }}
                >
                  {T.refetch}
                </Button>
                {!pickedApplication || !targetArtifact ? <span>{T.missing}</span> : null}
              </span>
            }
          >
            <Select
              multiple
              max={MAX_RELEASE_NODES}
              disabled={!canPick || submitRelease.isPending}
              searchable
              options={(outdated || nodes.error || nodes.isFetching ? [] : (nodes.data ?? [])).map(
                (n) => ({
                  value: n.id,
                  label: `${n.maintenance ? R.maintenanceLabel(n.name) : n.name} (${n.address})`,
                }),
              )}
            />
          </Form.Item>
          <MaintenanceNotice names={maintaining} />
          <div className="grid grid-cols-12 gap-x-6">
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item name="maxConcurrentDownloads" label={R.maxDownloads}>
                <NumberInput min={1} max={100} />
              </Form.Item>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-6">
              <Form.Item name="maxConcurrentInstalls" label={R.maxInstalls}>
                <NumberInput min={1} max={100} />
              </Form.Item>
            </div>
          </div>
        </Form>
      </FormDrawer>
      {upload && createOpen && s.upload && (
        <PackageUploadDrawer
          env={env}
          release={s}
          onClose={() => setUpload(false)}
          read={async () => (await artifacts.refetch({ throwOnError: true })).data ?? []}
          onSaved={({ id }) => {
            if (!s.current()) return
            void client.invalidateQueries({ queryKey: warehousePackages(env) })
            draft.markDirty()
            form.setFieldsValue({ artifactId: id, nodeIds: [] })
            setUpload(false)
            void toast.success(L.uploadSuccess)
          }}
        />
      )}
      {chooser && createOpen && canPick && pickedApplication && targetArtifact && (
        <NodePicker
          key={JSON.stringify([pickedApplication.id, targetArtifact.id])}
          rows={nodes.data ?? []}
          artifact={targetArtifact}
          application={pickedApplication.id}
          initial={form.getFieldValue('nodeIds') ?? []}
          cancel={() => setChooser(false)}
          confirm={(ids) => {
            setChooser(false)
            if (!s.current()) return
            draft.markDirty()
            form.setFields([{ name: 'nodeIds', value: ids, errors: [] }])
          }}
        />
      )}
    </>
  )
}
