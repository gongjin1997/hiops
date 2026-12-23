import { useCallback, useEffect, useState } from 'react'
import { useMatch } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import type { StepInputField } from '../api'
import { authKeys, usePermissions, type Navigation } from '@/lib/auth'
import {
  fieldError,
  replaceSource,
  repositoryDeclared,
  repositoryDigest,
  repositoryId,
  stepLabel,
  text,
  type Config,
  type Issue,
} from '../stepInputs'
import { CheckedKitFiles } from '../sqlKit/CheckedKitFiles'
import K from '../sqlKit/messages.json'
import { SqlFilePicker } from '../sqlFiles/SqlFilePicker'
import { currentSqlScope, useSqlScope, validFile, type SqlFile } from '../sqlFiles/candidates'
import F from '../sqlFiles/messages.json'
import { InlineSql, tooLong } from '../inlineSql/InlineSql'
import {
  RepositoryPicker,
  validChoice,
  type RepositoryChoice,
} from '../softwareFiles/RepositoryPicker'
import W from '../softwareFiles/messages.json'
import { ConnectionChoice, KitFiles, type KitSelection } from './StepCandidates'
import M from '../stepMessages.json'
import { AttachmentPicker } from '../attachmentCandidates/AttachmentPicker'
import { currentScope, useAttachmentScope } from '../attachmentCandidates/scope'
import A from '../attachmentCandidates/messages.json'
import {
  Button,
  Field,
  FormModal,
  Hint,
  Input,
  Notice,
  RadioGroup,
  Textarea,
  useConfirm,
} from '@/kit'

const C = msg.apps.components
type Props = {
  env: string
  config: Config
  readOnly?: boolean
  update: (config: Config) => void
  issues: Issue[]
  fields: StepInputField[]
}

export function ComponentSQL({ env, config, readOnly, update, issues, fields }: Props) {
  const confirm = useConfirm()
  const legacy = Object.hasOwn(config, 'target')
  const choose = async (connectionRef: string) => {
    if (readOnly || !connectionRef || (connectionRef === config.connectionRef && !legacy)) return
    if (
      legacy &&
      !(await confirm({
        title: C.replace,
        content: M.legacyTarget,
        okText: C.replace,
        warning: true,
      }))
    )
      return
    const next: Config = { ...config, connectionRef }
    if (legacy) delete next.target
    update(next)
  }
  return (
    <div data-field="connectionRef">
      <Field
        label={C.connection}
        required={fields.find((f) => f.key === 'connectionRef')?.required}
        error={fieldError(issues, 'connectionRef')}
      >
        <ConnectionChoice
          env={env}
          value={text(config.connectionRef)}
          disabled={readOnly}
          onSelect={(name) => void choose(name)}
        />
        {legacy && !readOnly && <Notice type="warning">{M.legacyTarget}</Notice>}
      </Field>
    </div>
  )
}

// 文件和 SQL 的每种来源互斥。已有来源以独立草稿更换，取消不回写。
type FileProps = Props & { sql: boolean }

export function FileSource(props: FileProps) {
  // 组件库也用这份来源表单。附件候选仅用于普通部署模板的文件分发。
  const template = useMatch('/console/env/:env/apps/templates/*')
  if (props.sql && template) {
    const locked = props.readOnly || template.params.env !== props.env
    return <TemplateSqlSource {...props} readOnly={locked} />
  }
  return !props.sql && template ? (
    <TemplateFileSource {...props} matched={template.params.env === props.env} />
  ) : (
    <SourceEditor {...props} />
  )
}

function TemplateSqlSource(props: FileProps) {
  const scope = useSqlScope(props.env)
  return (
    <SourceEditor key={JSON.stringify([props.env, scope])} {...props} templateSql scope={scope} />
  )
}

function TemplateFileSource({ matched, ...props }: FileProps & { matched: boolean }) {
  const scope = useAttachmentScope(props.env)
  const permissions = usePermissions(props.env)
  const warehouse =
    !!scope &&
    matched &&
    !permissions.error &&
    permissions.has('ops.record:read') &&
    repositoryDeclared(props.fields)
  return (
    <SourceEditor
      key={JSON.stringify([scope, matched, props.readOnly, warehouse])}
      {...props}
      template
      warehouse={warehouse}
      scope={matched ? scope : undefined}
    />
  )
}

function SourceEditor({
  env,
  config,
  readOnly,
  update,
  sql,
  fields,
  issues,
  template,
  templateSql,
  scope,
  warehouse,
}: FileProps & {
  template?: boolean
  templateSql?: boolean
  scope?: string
  warehouse?: boolean
}) {
  const client = useQueryClient()
  const fileKey = sql ? 'sqlFile' : 'filePath'
  const file = text(config[fileKey] ?? (!sql ? config.sourcePath : undefined))
  const kit = text(config.kittingFile)
  const inline = !sql && 'content' in config
  const stored = template && (repositoryId in config || repositoryDigest in config)
  const savedFile = { id: text(config[repositoryId]), sha256: text(config[repositoryDigest]) }
  const source = stored
    ? repositoryId
    : file
      ? fileKey
      : kit
        ? 'kittingFile'
        : sql && 'sqlContent' in config
          ? 'sqlContent'
          : fileKey
  const [draft, setDraft] = useState<{
    key: string
    value: string
    repository?: RepositoryChoice
    object?: SqlFile
  }>()
  const [pickedObject, setPickedObject] = useState<SqlFile>()
  const [choice, setChoice] = useState<KitSelection>()
  const [picked, setPicked] = useState<KitSelection>()
  const [tried, setTried] = useState(false)
  const sources = fields.filter(
    (f) => f.choice === 'source' && [fileKey, 'kittingFile', 'sqlContent'].includes(f.key),
  )
  const checkKit = templateSql && draft?.key === 'kittingFile'
  const kitField = sources.find((f) => f.key === 'kittingFile')
  const object = templateSql && draft?.key === 'sqlFile'
  const objectField = sources.find((f) => f.key === 'sqlFile')
  const displayed = templateSql && pickedObject?.sqlFile === file ? pickedObject : undefined
  const repository = draft?.key === repositoryId
  const direct = source === 'sqlContent'
  const error = fieldError(
    issues,
    fileKey,
    'kittingFile',
    'file-source',
    ...(sql ? ['sqlContent'] : []),
    ...(direct ? ['forceExecute', 'sqlVersion'] : []),
  )
  const label = sql ? C.sqlFile : template ? A.label : C.attachment
  const attachment = template && draft?.key === 'filePath'
  const attachmentSource = sources.find((f) => f.key === 'filePath')
  const close = useCallback(() => {
    setDraft(undefined)
    setChoice(undefined)
    setTried(false)
  }, [])
  // 保存中暂时只读。关闭未确认的弹窗，保留已确认的文件信息以便拒绝后核对。
  useEffect(() => {
    if (templateSql && readOnly) close()
  }, [templateSql, readOnly, close])
  const replace = () => {
    if (!draft || readOnly) return
    if (checkKit) {
      if (
        !scope ||
        currentSqlScope(client, env) !== scope ||
        !kitField ||
        kitField.unavailableReason
      )
        return
      if (!choice) {
        setTried(true)
        return
      }
    }
    if (object) {
      if (
        !scope ||
        currentSqlScope(client, env) !== scope ||
        !objectField ||
        objectField.unavailableReason
      )
        return
      const selected = draft.object
      if (!validFile(selected)) {
        setTried(true)
        return
      }
      if (selected.sqlFile !== file || 'sqlContent' in config || 'kittingFile' in config) {
        update(replaceSource(config, true, 'sqlFile', selected.sqlFile))
      }
      setPickedObject(selected)
      setPicked(undefined)
      close()
      return
    }
    if (repository) {
      const nav = client.getQueryData<Navigation>(authKeys.navigation(env))
      if (
        !warehouse ||
        !scope ||
        currentScope(client, env) !== scope ||
        !nav?.permissions.includes('ops.record:read')
      )
        return
      if (!validChoice(draft.repository)) {
        setTried(true)
        return
      }
      const next = replaceSource(config, false, repositoryId, draft.repository.id)
      update({ ...next, [repositoryDigest]: draft.repository.sha256 })
      setPicked(undefined)
      close()
      return
    }
    if (
      attachment &&
      (!scope ||
        !attachmentSource ||
        attachmentSource.unavailableReason ||
        currentScope(client, env) !== scope)
    )
      return
    const key = draft.key
    if (templateSql && key === 'sqlContent' && tooLong(draft.value)) return
    const path =
      key === 'kittingFile'
        ? choice?.item.relPath
        : key === 'sqlContent'
          ? draft.value
          : draft.value.trim()
    if (!path?.trim()) {
      setTried(true)
      return
    }
    const unchanged =
      key === source &&
      path === (direct ? config.sqlContent : file || kit) &&
      (key !== 'kittingFile' ||
        (picked?.version === choice?.version && picked?.item.sha256 === choice?.item.sha256))
    const staleSql =
      templateSql &&
      direct &&
      ['sqlFile', 'kittingFile', 'sqlVersion', 'forceExecute'].some((name) => name in config)
    if (
      !unchanged ||
      staleSql ||
      inline ||
      (attachment && 'sourcePath' in config) ||
      (file && kit && !('hostInfos' in config)) ||
      (direct && (config.sqlVersion || config.forceExecute)) ||
      (file && 'sourcePath' in config && 'filePath' in config)
    ) {
      update(replaceSource(config, sql, key, path))
      setPicked(choice)
      if (templateSql) setPickedObject(undefined)
    }
    close()
  }
  const unavailable = kitField?.unavailableReason
  return (
    <div data-field="file-source">
      <Field
        label={stored ? W.title : direct ? C.sqlText : kit && !file ? C.kit : label}
        required
        error={error}
      >
        {stored ? (
          !warehouse ? (
            <Notice type="warning">{W.denied}</Notice>
          ) : !validChoice(savedFile) || file || kit || inline ? (
            <Notice type="warning">{W.changed}</Notice>
          ) : (
            <div className="flex flex-col gap-1">
              <span>{savedFile.id}</span>
              <Hint>{savedFile.sha256}</Hint>
            </div>
          )
        ) : direct && templateSql ? (
          <InlineSql
            value={text(config.sqlContent)}
            readOnly={readOnly}
            onChange={(value) => update(replaceSource(config, true, 'sqlContent', value))}
          />
        ) : direct ? (
          <Textarea
            rows={5}
            aria-label={C.sqlText}
            disabled={readOnly}
            maxLength={2000}
            value={text(config.sqlContent)}
            onChange={(e) => update({ ...config, sqlContent: e.target.value })}
          />
        ) : displayed ? (
          <div className="flex flex-col gap-1">
            <span>{displayed.path}</span>
            <Hint>
              {F.digest}
              {msg.common.colon}
              {displayed.sha256}
            </Hint>
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2">
            {file || (inline ? C.inline : kit || M.missingSource)}
          </div>
        )}
        {kit && file && (
          <Hint>
            {C.kit}
            {msg.common.titleSep}
            {kit}
          </Hint>
        )}
        {kit && !file && unavailable && <Hint>{unavailable}</Hint>}
        {picked && picked.item.relPath === kit && (
          <Hint>
            {templateSql && K.checked + msg.common.titleSep}
            {picked.item.sha256}
          </Hint>
        )}
        {!readOnly && (
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                const key =
                  stored && warehouse
                    ? repositoryId
                    : templateSql
                      ? source
                      : direct
                        ? 'sqlContent'
                        : fileKey
                setDraft({
                  key,
                  value: direct ? text(config.sqlContent) : template || templateSql ? '' : file,
                })
              }}
            >
              {C.replaceFile}
            </Button>
          </div>
        )}
        {!readOnly && draft && (
          <FormModal
            open
            title={C.replaceFile}
            onClose={close}
            width={templateSql ? 800 : undefined}
            onSubmit={replace}
            submitText={C.replace}
            error={
              tried
                ? checkKit
                  ? K.required
                  : object
                    ? F.pick
                    : repository
                      ? W.pick
                      : attachment
                        ? A.pick
                        : msg.common.fieldRequired(stepLabel(draft.key))
                : undefined
            }
          >
            <div className="flex flex-col gap-3">
              {!!(file || kit || inline || direct || stored) && (
                <Notice type="warning">
                  {sql ? M.replaceSql : warehouse || stored ? W.replace : C.sourceChanged}
                </Notice>
              )}
              <RadioGroup
                aria-label={M.source}
                value={draft.key}
                options={[
                  ...sources.map((f) => ({
                    value: f.key,
                    label:
                      f.key === 'filePath'
                        ? M.attachment
                        : f.key === 'sqlContent'
                          ? M.direct
                          : f.key === 'sqlFile'
                            ? M.sqlObject
                            : stepLabel(f.key),
                  })),
                  ...(warehouse ? [{ value: repositoryId, label: W.title }] : []),
                ]}
                onChange={(next) => {
                  setChoice(undefined)
                  setTried(false)
                  setDraft({ key: next, value: '' })
                }}
              />
              {object ? (
                <>
                  {file && (
                    <Hint>
                      {F.current}
                      {msg.common.colon}
                      {displayed?.path ?? file}
                    </Hint>
                  )}
                  {!scope ? (
                    <Notice type="warning">{F.denied}</Notice>
                  ) : !objectField || objectField.unavailableReason ? (
                    <Notice type="warning">{F.unavailable}</Notice>
                  ) : (
                    <SqlFilePicker
                      env={env}
                      scope={scope}
                      selected={draft.object}
                      select={(item) => {
                        setDraft({ key: 'sqlFile', value: '', object: item })
                        setTried(false)
                      }}
                    />
                  )}
                </>
              ) : repository ? (
                warehouse &&
                scope && (
                  <RepositoryPicker
                    env={env}
                    scope={scope}
                    chosen={draft.repository}
                    onChange={(value) => {
                      setDraft({ key: repositoryId, value: '', repository: value })
                      setTried(false)
                    }}
                  />
                )
              ) : attachment ? (
                <>
                  {file && (
                    <Hint>
                      {A.current}
                      {msg.common.colon}
                      {file}
                    </Hint>
                  )}
                  {!scope ? (
                    <Notice type="warning">{A.denied}</Notice>
                  ) : !attachmentSource || attachmentSource.unavailableReason ? (
                    <Notice type="warning">{A.missing}</Notice>
                  ) : (
                    <AttachmentPicker
                      env={env}
                      scope={scope}
                      value={draft.value}
                      select={(value) => {
                        setDraft({ key: 'filePath', value })
                        setTried(false)
                      }}
                    />
                  )}
                </>
              ) : checkKit ? (
                !scope ? (
                  <Notice type="warning">{K.denied}</Notice>
                ) : !kitField || unavailable ? (
                  <Notice type="warning">{unavailable || K.unavailable}</Notice>
                ) : (
                  <CheckedKitFiles
                    env={env}
                    scope={scope}
                    selected={choice}
                    select={(v) => {
                      setChoice(v)
                      setTried(false)
                    }}
                  />
                )
              ) : draft.key === 'kittingFile' ? (
                <>
                  {unavailable && <Notice type="warning">{unavailable}</Notice>}
                  <KitFiles
                    env={env}
                    selected={choice}
                    select={(v) => {
                      setChoice(v)
                      setTried(false)
                    }}
                  />
                </>
              ) : draft.key === 'sqlContent' ? (
                <Field label={C.sqlText} required>
                  {templateSql ? (
                    <InlineSql
                      draft
                      value={draft.value}
                      onChange={(value) => {
                        setDraft({ ...draft, value })
                        setTried(false)
                      }}
                    />
                  ) : (
                    <Textarea
                      rows={5}
                      maxLength={2000}
                      aria-label={C.sqlText}
                      value={draft.value}
                      onChange={(e) => {
                        setDraft({ ...draft, value: e.target.value })
                        setTried(false)
                      }}
                    />
                  )}
                </Field>
              ) : (
                <Field label={label} required>
                  <Input
                    aria-label={label}
                    value={draft.value}
                    onChange={(e) => {
                      setDraft({ ...draft, value: e.target.value })
                      setTried(false)
                    }}
                  />
                </Field>
              )}
            </div>
          </FormModal>
        )}
      </Field>
    </div>
  )
}
