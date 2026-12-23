// 部署模板（docs/design/页面设计.md 7.4，P1）：模板导入导出、产品版本只读另存为、一键部署。运行组是“运行分组”菜单（D51）。
import { useEffect, useRef, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { Plus, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import { formatActorName, formatNumber } from '@/lib/format'
import D from './deployCountMessages.json'
import U from './templateUpdaterMessages.json'
import S from './templateVisibilityMessages.json'
import { usePermissions } from '@/lib/auth'
import { envHref, useCurrentEnvironment } from '@/lib/env'
import { EnvironmentGate } from './EnvironmentGate'
import { useTemplateLists } from './templateLists'
import P from './templateListMessages.json'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { appsKeys, importTemplate, saveAsTemplate, type DeployTemplate } from '../api'
import { parameterError } from '../parameters'
import { blocked, containsCustom } from '../legacySteps/model'
import { TemplateBatchTable } from '../batchExport/BatchTemplateExport'
import { TemplateExportDialog } from '../templateExport/TemplateExportDialog'
import {
  deployHref,
  hasCommon,
  hasRevision,
  product,
  useIntent,
  validVersion,
} from '../versions/requests'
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
  toast,
  Tooltip,
} from '@/kit'

const T = msg.apps.templates

// 列表投影仅对应当前环境的当前版本。旧响应缺少的值不从历史版或其他行补齐。
type TemplateListRow = DeployTemplate & {
  deployCount?: unknown
  updatedByName?: unknown
  visibilityScope?: unknown
  appId?: string
  envId?: string
  currentVersion?: string
  current?: boolean
}

function isCurrentVersion(env: string, row: TemplateListRow) {
  return (
    (row.envId === undefined || row.envId === env) &&
    (row.current === undefined || row.current === true) &&
    (row.currentVersion === undefined || row.currentVersion === row.version) &&
    typeof row.version === 'string' &&
    validVersion(row.version)
  )
}

// 旧 share 和来源描述的是其他属性。只接受当前列表明确返回的可见范围。
function visibility(env: string, app: string | undefined, row: TemplateListRow) {
  if (
    row.visibilityScope !== 'environment' ||
    !isCurrentVersion(env, row) ||
    (row.appId !== undefined && row.appId !== app)
  ) {
    return <span className="text-muted-foreground">{S.unknown}</span>
  }
  return (
    <span title={S.description}>
      <Tag>{S.environment}</Tag>
    </span>
  )
}

// 只接收服务端的显示姓名。Person 在缺姓名时会显示登录名，这里不传账号或创建人。
function currentUpdater(env: string, row: TemplateListRow) {
  const name = typeof row.updatedByName === 'string' ? row.updatedByName.trim() : ''
  const internalId = /[a-f\d]{32}|[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}|^\d+$/i
  if (
    !isCurrentVersion(env, row) ||
    !/[^\p{White_Space}\p{Cf}]/u.test(name) ||
    /[\p{Cc}\p{Bidi_Control}]/u.test(name) ||
    internalId.test(name)
  ) {
    return <span className="text-muted-foreground">{U.unknown}</span>
  }
  const display = formatActorName(name)
  return (
    <span title={display}>
      <Person name={display} />
    </span>
  )
}

function currentDeployCount(env: string, row: TemplateListRow) {
  const { deployCount } = row
  if (
    !isCurrentVersion(env, row) ||
    typeof deployCount !== 'number' ||
    !Number.isSafeInteger(deployCount) ||
    deployCount < 0
  ) {
    return <span className="text-muted-foreground">{D.unknown}</span>
  }
  const value = deployCount === 0 ? '0' : formatNumber(deployCount)
  return (
    <span title={value}>
      <Mono>{value}</Mono>
    </span>
  )
}

export function TemplatesPage() {
  return (
    <EnvironmentGate>
      {(env, app) => <EnvironmentTemplates key={JSON.stringify([env, app])} env={env} />}
    </EnvironmentGate>
  )
}

function EnvironmentTemplates({ env }: { env: string }) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const current = useCurrentEnvironment().env
  const copyIntent = useIntent()
  const canExport = !perms.error && perms.has('deploy.template:read')
  const canWrite = !perms.error && perms.has('deploy.template:write')
  const canExec = !perms.error && perms.has('deploy.stack:execute')
  const { templates, list, search, pagination, limited } = useTemplateLists(
    env,
    current?.appId,
    'templates',
    canWrite,
  )
  // 读文件期间切换环境或离开页面，丢弃这次导入
  const importing = useRef(0)
  useEffect(
    () => () => {
      importing.current++
    },
    [env],
  )

  const [exportTarget, setExportTarget] = useState<DeployTemplate>()
  const [saveAsTarget, setSaveAsTarget] = useState<DeployTemplate | null>(null)
  const [saveAsForm] = Form.useForm<{ name: string; version?: string; description?: string }>()

  const doSaveAs = useAction(
    async (v: { name: string; version?: string; description?: string }) => {
      if (
        !canWrite ||
        !saveAsTarget?.version ||
        !hasRevision(saveAsTarget.revision) ||
        hasCommon(saveAsTarget.steps) ||
        containsCustom(saveAsTarget.steps)
      )
        throw new Error(V.unverified)
      const { id, version, revision } = saveAsTarget
      const saved = await saveAsTemplate(
        env,
        id,
        v,
        { version, revision },
        copyIntent.key(env, id, version, revision, v),
      )
      if (!saved?.id || saved.id === id || product(saved)) throw new Error(V.invalidResponse)
      return saved
    },
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      errorToast: false,
      onSuccess: (created) => {
        copyIntent.reset()
        setSaveAsTarget(null)
        navigate(envHref(env, `apps/templates/${enc(created.id)}/edit`))
      },
    },
  )

  const doImport = useAction((tpl: DeployTemplate) => importTemplate(env, tpl), {
    invalidate: [appsKeys.templates(env)],
    success: T.imported,
    errorToast: false,
  })

  const handleImportFile = async (file: File | undefined) => {
    if (!canWrite || !file || doImport.isPending) return
    doImport.reset()
    const seq = ++importing.current
    try {
      const text = await file.text()
      if (seq !== importing.current) return
      // 兼容旧 amName / declaredVars / stepParams。导入原始字段，由后端统一校验和规范化。
      const parsed = JSON.parse(text)
      const tpl = parsed?.template ?? parsed
      if (
        !tpl ||
        (!tpl.name && !tpl.amName) ||
        (Array.isArray(tpl.steps) && containsCustom(tpl.steps))
      ) {
        void toast.error(T.importInvalid)
        return
      }
      doImport.mutate(tpl)
    } catch {
      void toast.error(T.importInvalid)
    }
  }

  const rangeHint = limited && (
    <Notice
      action={
        list.page > 1 && (
          <Button variant="outline" size="sm" onClick={() => list.setPage(1)}>
            {P.first}
          </Button>
        )
      }
    >
      {list.filtered ? P.limitedSearch : P.limited}
    </Notice>
  )
  const tplCols: Column<DeployTemplate>[] = [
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
      render: (_, r) => <Mono>{r.version || msg.common.empty}</Mono>,
    },
    {
      key: 'visibilityScope',
      label: S.title,
      title: (
        <Tooltip content={S.environment + ' · ' + S.description}>
          <span tabIndex={0}>{S.title}</span>
        </Tooltip>
      ),
      width: 80,
      defaultHidden: true,
      render: (_, row) => visibility(env, current?.appId, row),
    },
    {
      key: 'src',
      title: T.cols.source,
      width: 112,
      render: (_, r) => (
        <Tag>{r.readOnly || r.sourceVersionId ? T.sourceVersion : T.sourceLocal}</Tag>
      ),
    },
    {
      key: 'steps',
      title: T.cols.steps,
      width: 80,
      align: 'right',
      defaultHidden: true,
      render: (_, r) => String(r.steps?.length ?? 0),
    },
    {
      key: 'deployCount',
      label: V.count,
      title: <span title={D.scope}>{V.count}</span>,
      align: 'right',
      width: 84,
      render: (_, row) => currentDeployCount(env, row),
    },
    {
      key: 'params',
      title: T.cols.params,
      width: 88,
      align: 'right',
      defaultHidden: true,
      render: (_, r) => String(r.parameters?.length ?? 0),
    },
    {
      key: 'updatedByName',
      title: U.title,
      width: 96,
      defaultHidden: true,
      render: (_, row) => currentUpdater(env, row),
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
            canExec && r.version && !hasCommon(r.steps) && !blocked(r.steps ?? [])
              ? {
                  key: 'dep',
                  label: T.deploy,
                  onClick: () => navigate(deployHref(env, r.id, r.version)),
                }
              : false,
            canWrite &&
            !!r.version &&
            hasRevision(r.revision) &&
            !hasCommon(r.steps) &&
            !containsCustom(r.steps)
              ? {
                  key: 'saveAs',
                  label: T.saveAs,
                  onClick: () => {
                    doSaveAs.reset()
                    saveAsForm.setFieldsValue({
                      name: `${r.name}-copy`,
                      version: r.version,
                      description: r.description ?? '',
                    })
                    setSaveAsTarget(r)
                  },
                }
              : false,
            canExport && { key: 'exp', label: T.export, onClick: () => setExportTarget(r) },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <TemplateBatchTable
        toolbar={{
          search: { ...search, placeholder: T.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: templates.query.dataUpdatedAt,
          onRefresh: () => void templates.query.refetch(),
          refreshing: templates.query.isFetching,
          actions: canWrite ? (
            <div className="flex flex-wrap items-center gap-2">
              <FileButton
                icon={<Upload />}
                loading={doImport.isPending}
                accept=".json,application/json"
                onPick={(f) => void handleImportFile(f)}
              >
                {T.import}
              </FileButton>
              <Button onClick={() => navigate(envHref(env, 'apps/templates/new'))}>
                <Plus />
                {T.add}
              </Button>
            </div>
          ) : undefined,
        }}
        id="apps.templates"
        notice={
          (canWrite && !!doImport.error) || rangeHint ? (
            <>
              {canWrite && !!doImport.error && (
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
              )}
              {rangeHint}
            </>
          ) : undefined
        }
        key={JSON.stringify([
          list.q,
          list.page,
          list.pageSize,
          canExport,
          templates.query.dataUpdatedAt,
        ])}
        {...pagination}
        env={env}
        allowed={canExport}
        columns={tplCols}
        data={templates.data?.items}
        rowKey={(r) => r.id}
        query={templates.query}
        noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
        empty={{ title: T.empty, description: T.emptyDesc }}
      />
      {canExport && exportTarget && templates.data?.items.includes(exportTarget) && (
        <TemplateExportDialog
          key={exportTarget.id}
          env={env}
          template={exportTarget}
          onClose={() => setExportTarget(undefined)}
        />
      )}
      <FormModal
        open={canWrite && saveAsTarget !== null}
        title={saveAsTarget ? T.saveAsTitle(saveAsTarget.name) : ''}
        submitText={T.saveAs}
        submitting={doSaveAs.isPending}
        error={parameterError(doSaveAs.error)}
        onClose={() => setSaveAsTarget(null)}
        onSubmit={() => {
          if (canWrite && saveAsTarget) saveAsForm.submit()
        }}
      >
        <Form
          form={saveAsForm}
          disabled={doSaveAs.isPending}
          onFinish={(v) => {
            if (!doSaveAs.isPending) doSaveAs.mutate(v)
          }}
        >
          <Form.Item
            name="name"
            label={T.saveAsName}
            rules={[
              { required: true, whitespace: true },
              {
                validator: (_, v?: string) =>
                  v?.trim() === saveAsTarget?.name.trim()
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
