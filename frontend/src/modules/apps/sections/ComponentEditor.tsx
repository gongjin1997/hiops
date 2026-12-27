import { hostIssues } from '../hostOperations/validate'
import { hostError } from '../hostOperations/errors'
import { useEffect, useRef, useState } from 'react'

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { remainingIssues } from '../stepInputs'
import { apiSaveError } from '../apiStep/input'
import { useApiStep } from '../apiStep/useApiStep'
import { useConfigUpdates } from '../configUpdates'
import {
  appsKeys,
  saveComponent,
  useComponent,
  useStepTypes,
  type ComponentTemplate,
  type TemplateStep,
} from '../api'
import { StepOrchestrator } from './StepOrchestrator'
import s from '../apps.module.css'
import { usePageCrumbs } from '@/lib/page/meta'
import {
  Button,
  DescriptionList,
  ErrorState,
  Field,
  FormDrawer,
  FormLock,
  Hint,
  Input,
  Loading,
  Mono,
  Notice,
  Panel,
  Person,
  Switch,
  Textarea,
  Time,
  useCloseGuard,
  useUnsavedGuard,
} from '@/kit'

const C = msg.apps.components
const T = msg.common

export function ComponentDetails({
  env,
  id,
  close,
}: {
  env: string
  id: string
  close: () => void
}) {
  const detail = useComponent(env, id, true)
  const item = detail.data
  const source = item?.legacySource
  return (
    <FormDrawer
      title={item ? C.viewTitle(item.name) : T.detail}
      open
      size={720}
      readOnly
      onClose={close}
      onSubmit={close}
    >
      {detail.error ? (
        <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />
      ) : !item ? (
        <Loading />
      ) : (
        <div className="flex flex-col gap-4">
          <DescriptionList
            columns={2}
            items={[
              { label: C.code, value: <Mono>{item.code || T.empty}</Mono> },
              {
                label: C.state,
                value: [C.revision(item.revision), item.disabled ? T.disabled : T.enabled].join(
                  T.titleSep,
                ),
              },
              { label: C.category, value: item.category || T.empty },
              { label: C.cols.steps, value: item.stepCount },
              { label: C.updatedBy, value: <Person name={formatActorName(item.updatedBy)} /> },
              { label: C.cols.updatedAt, value: <Time value={item.updatedAt} /> },
              { label: C.description, value: item.description || T.empty, span: 'all' },
            ]}
          />
          {item.disabledReason && <Notice type="warning">{item.disabledReason}</Notice>}
          {source && (
            <details>
              <summary>
                {C.oldContent} {source.contentType}
              </summary>
              {source.redacted ? (
                <Notice>{C.hidden}</Notice>
              ) : (
                <pre className="whitespace-pre-wrap font-mono [overflow-wrap:anywhere]">
                  {source.content}
                </pre>
              )}
            </details>
          )}
          {!!item.steps.length && (
            <div className={s.preview}>
              <StepOrchestrator
                env={env}
                steps={item.steps}
                onChange={() => undefined}
                readOnly
                allowInsertComponent={false}
              />
            </div>
          )}
        </div>
      )}
    </FormDrawer>
  )
}

type EditorProps = { env: string; id?: string; copy?: boolean; close: () => void }

export function ComponentEditor(props: EditorProps) {
  const query = useComponent(props.env, props.id ?? '')
  // 编辑器占满整页而地址不变：面包屑补上“组件 / 编辑”，页面不另放标题
  usePageCrumbs(
    props.id
      ? [
          query.data && { label: query.data.name },
          { label: props.copy ? C.copyTitle : C.editTitle },
        ]
      : [{ label: C.addTitle }],
  )
  if (props.id && (query.error || !query.data || query.data.readOnly)) {
    return (
      <Panel
        footer={
          <>
            <Button variant="outline" onClick={props.close}>
              {T.back}
            </Button>
          </>
        }
      >
        {query.error ? (
          <ErrorState error={query.error} onRetry={() => void query.refetch()} />
        ) : query.data ? (
          <Notice type="warning">{query.data.disabledReason || C.readOnly}</Notice>
        ) : (
          <Loading />
        )}
      </Panel>
    )
  }
  return <EditForm {...props} initial={query.data} />
}

function EditForm({ env, initial, copy, close }: EditorProps & { initial?: ComponentTemplate }) {
  // 修订和步骤取同一次读取的快照。查看新修订不会给旧草稿替换 revision。
  const [original] = useState(copy ? undefined : initial)
  const [name, setName] = useState(original?.name ?? '')
  const [code, setCode] = useState(original?.code ?? '')
  const [description, setDescription] = useState(initial?.description ?? '')
  const [category, setCategory] = useState(initial?.category ?? '')
  const [disabled, setDisabled] = useState(initial?.disabled ?? false)
  const [steps, setSteps] = useState<TemplateStep[]>(initial?.steps ?? [])
  const registry = useStepTypes(env)
  const configState = useConfigUpdates(
    env,
    steps,
    JSON.stringify(['component', initial?.id, initial?.revision]),
    registry.isError ? undefined : registry.data,
  )
  const apiState = useApiStep({
    env,
    steps,
    registry: registry.isError ? undefined : registry.data,
    scope: JSON.stringify(['component', initial?.id, initial?.revision]),
    component: true,
    editing: true,
  })
  const [localErrors, setLocalErrors] = useState<FieldError[]>([])
  const [tried, setTried] = useState(false)
  const [latest, setLatest] = useState(false)
  const lock = useRef(false)
  const dirty =
    name !== (original?.name ?? '') ||
    code !== (original?.code ?? '') ||
    category !== (initial?.category ?? '') ||
    description !== (initial?.description ?? '') ||
    disabled !== !!initial?.disabled ||
    (initial ? steps !== initial.steps : steps.length > 0)
  useUnsavedGuard(dirty)
  const cancel = useCloseGuard(dirty, close)
  const save = useAction(
    () =>
      saveComponent(
        env,
        {
          name: name.trim(),
          code: code.trim(),
          category: category.trim(),
          description,
          disabled,
          steps,
        },
        original,
      ).catch((err) => {
        throw hostError(apiSaveError(err, steps), steps)
      }),
    {
      success: original ? C.saved : C.created,
      invalidate: [appsKeys.components(env)],
      errorToast: false,
      onSuccess: close,
    },
  )
  const errors = isApiError(save.error) ? save.error.fieldErrors : localErrors
  const field = (key: string) => errors.find((e) => e.field === key)?.message
  const conflict = !!field('revision')
  const submit = () => {
    if (lock.current || conflict) return
    setTried(true)
    if (!name.trim() || !code.trim() || steps.length === 0) return
    const issues = [
      ...configState.validate([], true),
      ...apiState.validate([]),
      ...hostIssues(steps, [], registry.isError ? undefined : registry.data, [], true),
    ]
    setLocalErrors(issues)
    if (issues.length) return
    lock.current = true
    save.mutate(undefined, {
      onError: apiState.rejected,
      onSettled: () => {
        lock.current = false
      },
    })
  }
  const change = () => {
    if (save.isError && !conflict) save.reset()
  }
  const nameError = tried && !name.trim() ? T.fieldRequired(C.name) : field('name')
  const codeError = tried && !code.trim() ? T.fieldRequired(C.code) : field('code')
  const issue = conflict
    ? C.conflict
    : save.error
      ? errorText(save.error)
      : tried && !steps.length
        ? C.needStep
        : ''
  const feedback = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (issue) feedback.current?.scrollIntoView?.({ block: 'nearest' })
  }, [issue])

  return (
    <Panel
      status={
        [original && C.revision(original.revision), dirty && T.unsavedChanges]
          .filter(Boolean)
          .join(T.titleSep) || undefined
      }
      footer={
        <>
          <Button variant="outline" disabled={save.isPending} onClick={() => void cancel()}>
            {T.cancel}
          </Button>
          <Button
            disabled={conflict || configState.unavailable || configState.busy || !!apiState.warning}
            loading={save.isPending}
            onClick={submit}
          >
            {C.save}
          </Button>
        </>
      }
    >
      <FormLock locked={save.isPending}>
        <div className="flex flex-col gap-4">
          {copy && <Notice>{C.copyHint}</Notice>}
          {original && !original.code && <Notice>{C.legacyHint}</Notice>}
          <div className="grid grid-cols-12 gap-x-6 gap-y-5">
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Field label={C.name} required error={nameError}>
                <Input
                  aria-label={C.name}
                  value={name}
                  maxLength={64}
                  aria-invalid={!!nameError}
                  onChange={(e) => {
                    setName(e.target.value)
                    change()
                  }}
                />
              </Field>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Field label={C.code} required error={codeError}>
                <Input
                  className="font-mono"
                  aria-label={C.code}
                  value={code}
                  maxLength={64}
                  aria-invalid={!!codeError}
                  onChange={(e) => {
                    setCode(e.target.value)
                    change()
                  }}
                />
              </Field>
            </div>
            <div className="col-span-12 min-w-0 lg:col-span-4">
              <Field label={C.category} error={field('category')}>
                <Input
                  aria-label={C.category}
                  value={category}
                  maxLength={64}
                  onChange={(e) => {
                    setCategory(e.target.value)
                    change()
                  }}
                />
              </Field>
            </div>
          </div>
          <Field label={C.description} error={field('description')}>
            <Textarea
              rows={2}
              aria-label={C.description}
              maxLength={5000}
              value={description}
              onChange={(e) => {
                setDescription(e.target.value)
                change()
              }}
            />
          </Field>
          <div className="flex flex-wrap items-center gap-2">
            <Switch
              aria-label={T.disable}
              checked={disabled}
              onChange={(value) => {
                setDisabled(value)
                change()
              }}
            />
            {T.disable}
            <Hint>{C.stateHint}</Hint>
          </div>
          <span className="font-medium">{C.steps}</span>
          <div ref={feedback}>
            {issue && (
              <Notice
                type="error"
                action={
                  conflict && (
                    <Button variant="outline" size="sm" onClick={() => setLatest(true)}>
                      {C.latest}
                    </Button>
                  )
                }
              >
                {issue}
              </Notice>
            )}
          </div>
          {configState.warning && <Notice type="warning">{configState.warning}</Notice>}
          <StepOrchestrator
            env={env}
            steps={steps}
            configState={configState}
            apiState={apiState}
            errors={errors}
            allowInsertComponent={false}
            onChange={(value) => {
              setLocalErrors(remainingIssues(errors, steps, value))
              setSteps(value)
              change()
            }}
          />
        </div>
      </FormLock>
      {original && latest && (
        <ComponentDetails env={env} id={original.id} close={() => setLatest(false)} />
      )}
    </Panel>
  )
}
