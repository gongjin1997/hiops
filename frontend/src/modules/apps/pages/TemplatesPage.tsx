// 部署模板（页面设计「部署模板」，列表模式）：模板导入导出、产品版本只读另存为、一键部署。组合模板是“组合模板”菜单（D51）。
import { useSectionPanel } from '@/lib/env/useSectionPanel'
import { useIntent } from '../intent'
import type { DeployTemplateListItem } from '@/api/schema'
import { useState } from 'react'
import { useNavigate } from '@/lib/router'
import { hueOf } from '@/lib/kind'

import { Plus, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import { formatActorName, formatNumber } from '@/lib/format'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useLastPage, useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { appsKeys, importTemplate, saveAsTemplate, usePagedTemplates } from '../api'
import { parameterError } from '../parameters'
import { TemplateBatchTable } from '../batchExport/BatchTemplateExport'
import { TemplateExportDialog } from '../templateExport/TemplateExportDialog'
import { parseTemplateFile } from '../exportFile'
import { deployHref, product, validVersion } from '../versions/requests'
import V from '../versions/messages.json'
import {
  Button,
  type Column,
  FileButton,
  Form,
  FormModal,
  Input,
  Mono,
  NameLink,
  Notice,
  Person,
  RowActions,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.apps.templates

type CopyFields = { name: string; version?: string; description?: string }

export function TemplatesPage() {
  const env = useRequiredEnvId()
  return <Templates key={env} env={env} />
}

function Templates({ env }: { env: string }) {
  const panelHeader = useSectionPanel(env, 'apps.templates', 'templates')
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const copyIntent = useIntent()
  const canWrite = perms.has('deploy.template:write')
  const canExec = perms.has('deploy.stack:execute')
  const list = useListState()
  const { q, page, pageSize } = list
  const query = usePagedTemplates(env, { page, pageSize, q: q || undefined })
  useLastPage(list, query.data?.total)

  const [exportTarget, setExportTarget] = useState<DeployTemplateListItem>()
  const [saveAsTarget, setSaveAsTarget] = useState<DeployTemplateListItem>()
  const [saveAsForm] = Form.useForm<CopyFields>()
  const [saveAsDirty, setSaveAsDirty] = useState(false)

  const doSaveAs = useAction(
    async ({ source, fields }: { source: DeployTemplateListItem; fields: CopyFields }) => {
      const { id, version, revision } = source
      return saveAsTemplate(
        env,
        id,
        fields,
        { version, revision },
        copyIntent.key(env, id, version, revision, fields),
      )
    },
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      errorToast: false,
      onSuccess: (created) => {
        copyIntent.reset()
        setSaveAsTarget(undefined)
        navigate(envHref(env, `apps/templates/${enc(created.id)}/edit`))
      },
    },
  )

  const doImport = useAction(
    async (file: File) => importTemplate(env, await parseTemplateFile(file)),
    { invalidate: [appsKeys.templates(env)], success: T.imported, errorToast: false },
  )

  const openSaveAs = (row: DeployTemplateListItem) => {
    doSaveAs.reset()
    saveAsForm.setFieldsValue({
      name: `${row.name}-copy`,
      version: row.version,
      description: row.description ?? '',
    })
    setSaveAsDirty(false)
    setSaveAsTarget(row)
  }

  const columns: Column<DeployTemplateListItem>[] = [
    {
      key: 'name',
      title: T.cols.name,
      width: 152,
      render: (_, r) => (
        <NameLink to={envHref(env, `apps/templates/${enc(r.id)}/edit`)}>{r.name}</NameLink>
      ),
    },
    {
      key: 'ver',
      title: V.current + T.cols.version,
      width: 80,
      render: (_, r) => <Mono>{r.version}</Mono>,
    },
    {
      key: 'src',
      title: T.cols.source,
      width: 112,
      render: (_, r) => (
        <Tag hue={hueOf('source', product(r) ? 'version' : 'local')}>
          {product(r) ? T.sourceVersion : T.sourceLocal}
        </Tag>
      ),
    },
    {
      key: 'steps',
      title: T.cols.steps,
      width: 80,
      align: 'right',
      showFrom: 1120,
      render: (_, r) => r.stepCount,
    },
    {
      key: 'deployCount',
      label: V.count,
      title: <span title={V.countScope}>{V.count}</span>,
      align: 'right',
      width: 84,
      render: (_, r) => formatNumber(r.deployCount),
    },
    {
      key: 'params',
      title: T.cols.params,
      width: 88,
      align: 'right',
      showFrom: 1120,
      render: (_, r) => r.parameterCount,
    },
    {
      key: 'updatedByName',
      title: V.by,
      width: 96,
      ellipsis: true,
      showFrom: 1120,
      render: (_, r) => <Person name={formatActorName(r.updatedByName)} />,
    },
    {
      key: 'upd',
      title: T.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: T.cols.actions,
      width: 152,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec &&
              r.runnable && {
                key: 'dep',
                label: T.deploy,
                onClick: () => navigate(deployHref(env, r.id, r.version)),
              },
            canWrite && { key: 'saveAs', label: T.saveAs, onClick: () => openSaveAs(r) },
            { key: 'exp', label: T.export, onClick: () => setExportTarget(r) },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <TemplateBatchTable
        env={env}
        id="apps.templates"
        panel={panelHeader}
        toolbar={{
          search: { value: q, onChange: list.setQ, placeholder: T.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite && (
            <div className="flex flex-wrap items-center gap-2">
              <FileButton
                icon={<Upload />}
                loading={doImport.isPending}
                accept=".json,application/json"
                onPick={(file) => {
                  if (file && !doImport.isPending) doImport.mutate(file)
                }}
              >
                {T.import}
              </FileButton>
              <Button onClick={() => navigate(envHref(env, 'apps/templates/new'))}>
                <Plus />
                {T.add}
              </Button>
            </div>
          ),
        }}
        notice={
          !!doImport.error && (
            <Notice
              type="error"
              action={
                <Button variant="outline" size="sm" onClick={() => doImport.reset()}>
                  {msg.common.close}
                </Button>
              }
            >
              {parameterError(doImport.error)}
            </Notice>
          )
        }
        columns={columns}
        data={query.data?.items}
        rowKey={(r) => r.id}
        query={query}
        page={page}
        pageSize={pageSize}
        total={query.data?.total}
        onPageChange={list.setPage}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        empty={{ title: T.empty, description: T.emptyDesc }}
      />
      {exportTarget && (
        <TemplateExportDialog
          key={exportTarget.id}
          env={env}
          template={exportTarget}
          onClose={() => setExportTarget(undefined)}
        />
      )}
      <FormModal
        open={canWrite && !!saveAsTarget}
        title={saveAsTarget ? T.saveAsTitle(saveAsTarget.name) : ''}
        submitText={T.saveAs}
        submitting={doSaveAs.isPending}
        dirty={saveAsDirty}
        error={parameterError(doSaveAs.error)}
        onClose={() => setSaveAsTarget(undefined)}
        onSubmit={() => saveAsForm.submit()}
      >
        <Form
          form={saveAsForm}
          disabled={doSaveAs.isPending}
          onValuesChange={() => setSaveAsDirty(true)}
          onFinish={(fields) => {
            if (saveAsTarget && !doSaveAs.isPending)
              doSaveAs.mutate({ source: saveAsTarget, fields })
          }}
        >
          <Form.Item
            name="name"
            label={T.saveAsName}
            rules={[
              { required: true, whitespace: true },
              {
                validator: (_, v?: string) =>
                  v?.trim() === saveAsTarget?.name
                    ? Promise.reject(new Error(V.nameRequired))
                    : Promise.resolve(),
              },
            ]}
          >
            <Input />
          </Form.Item>
          <Form.Item
            name="version"
            label={T.saveAsVersion}
            rules={[
              {
                validator: (_, value?: string) =>
                  !value || validVersion(value)
                    ? Promise.resolve()
                    : Promise.reject(new Error(V.invalid)),
              },
            ]}
          >
            <Input />
          </Form.Item>
          <Form.Item name="description" label={T.saveAsDesc}>
            <Textarea rows={2} />
          </Form.Item>
        </Form>
      </FormModal>
    </>
  )
}
