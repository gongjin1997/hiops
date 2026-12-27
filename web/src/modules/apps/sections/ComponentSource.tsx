import { useCallback, useEffect, useState } from 'react'
import { useMatch } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import type { StepInputField } from '../api'
import { fieldError, replaceSql, stepLabel, text, type Config, type Issue } from '../stepInputs'
import { CheckedKitFiles } from '../sqlKit/CheckedKitFiles'
import K from '../sqlKit/messages.json'
import { SqlFilePicker } from '../sqlFiles/SqlFilePicker'
import { currentSqlScope, useSqlScope, validFile, type SqlFile } from '../sqlFiles/candidates'
import F from '../sqlFiles/messages.json'
import { InlineSql, tooLong } from '../inlineSql/InlineSql'
import { ConnectionChoice, KitFiles, type KitSelection } from './StepCandidates'
import M from '../stepMessages.json'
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

// SQL 的每种来源互斥。已有来源以独立草稿更换，取消不回写。
export function SqlSource(props: Props) {
  const template = useMatch('/console/env/:env/apps/templates/*')
  if (!template) return <SourceEditor {...props} />
  const locked = props.readOnly || template.params.env !== props.env
  return <TemplateSqlSource {...props} readOnly={locked} />
}

function TemplateSqlSource(props: Props) {
  const scope = useSqlScope(props.env)
  return (
    <SourceEditor key={JSON.stringify([props.env, scope])} {...props} templateSql scope={scope} />
  )
}

function SourceEditor({
  env,
  config,
  readOnly,
  update,
  fields,
  issues,
  templateSql,
  scope,
}: Props & { templateSql?: boolean; scope?: string }) {
  const client = useQueryClient()
  const file = text(config.sqlFile)
  const kit = text(config.kittingFile)
  const source = file
    ? 'sqlFile'
    : kit
      ? 'kittingFile'
      : 'sqlContent' in config
        ? 'sqlContent'
        : 'sqlFile'
  const [draft, setDraft] = useState<{ key: string; value: string; object?: SqlFile }>()
  const [pickedObject, setPickedObject] = useState<SqlFile>()
  const [choice, setChoice] = useState<KitSelection>()
  const [picked, setPicked] = useState<KitSelection>()
  const [tried, setTried] = useState(false)
  const sources = fields.filter(
    (f) => f.choice === 'source' && ['sqlFile', 'kittingFile', 'sqlContent'].includes(f.key),
  )
  const checkKit = templateSql && draft?.key === 'kittingFile'
  const kitField = sources.find((f) => f.key === 'kittingFile')
  const object = templateSql && draft?.key === 'sqlFile'
  const objectField = sources.find((f) => f.key === 'sqlFile')
  const displayed = templateSql && pickedObject?.sqlFile === file ? pickedObject : undefined
  const direct = source === 'sqlContent'
  const error = fieldError(
    issues,
    'sqlFile',
    'kittingFile',
    'sqlContent',
    'file-source',
    ...(direct ? ['forceExecute', 'sqlVersion'] : []),
  )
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
        update(replaceSql(config, 'sqlFile', selected.sqlFile))
      }
      setPickedObject(selected)
      setPicked(undefined)
      close()
      return
    }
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
      (file && kit) ||
      (direct && (config.sqlVersion || config.forceExecute))
    ) {
      update(replaceSql(config, key, path))
      setPicked(choice)
      if (templateSql) setPickedObject(undefined)
    }
    close()
  }
  const unavailable = kitField?.unavailableReason
  return (
    <div data-field="file-source">
      <Field label={direct ? C.sqlText : kit && !file ? C.kit : C.sqlFile} required error={error}>
        {direct && templateSql ? (
          <InlineSql
            value={text(config.sqlContent)}
            readOnly={readOnly}
            onChange={(value) => update(replaceSql(config, 'sqlContent', value))}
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
          <div className="flex flex-wrap items-center gap-2">{file || kit || M.missingSource}</div>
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
                setDraft({
                  key: templateSql ? source : direct ? 'sqlContent' : 'sqlFile',
                  value: direct ? text(config.sqlContent) : templateSql ? '' : file,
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
                    : msg.common.fieldRequired(stepLabel(draft.key))
                : undefined
            }
          >
            <div className="flex flex-col gap-3">
              {!!(file || kit || direct) && <Notice type="warning">{M.replaceSql}</Notice>}
              <RadioGroup
                aria-label={M.source}
                value={draft.key}
                options={sources.map((f) => ({
                  value: f.key,
                  label:
                    f.key === 'sqlContent'
                      ? M.direct
                      : f.key === 'sqlFile'
                        ? M.sqlObject
                        : stepLabel(f.key),
                }))}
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
                <Field label={C.sqlFile} required>
                  <Input
                    aria-label={C.sqlFile}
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
