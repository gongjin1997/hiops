// 共享步骤编排器（DESIGN.md「步骤编排器」、页面设计「部署模板」、R1）：供部署模板与组件模板共用；按后端已注册步骤类型渲染结构化属性表单，禁止原始 JSON。
// 本环境暂不满足条件的步骤类型（没有在线执行节点、没有已登记脚本、没有容器集群）照样可以加：
// 模板先于节点上线编排是常态。步骤卡片和属性面板标出缺的条件和“去配置”，部署时由预检和执行器拦下。
import { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from '@/lib/router'
import { ArrowDown, ArrowUp, Boxes, Plus, Trash2, TriangleAlert } from 'lucide-react'
import { msg } from '@/i18n'
import type { TemplateParam } from '@/api/schema'
import { usePermissions } from '@/lib/auth'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { labelOf } from '@/lib/status'
import type { FieldError } from '@/lib/request/errors'
import { ApiFields, RuleActions } from '../apiStep/ApiFields'
import { SEND } from '../apiStep/rules'
import { initialRequest } from '../apiStep/input'
import type { ApiStepState } from '../apiStep/useApiStep'
import L from '../apiStep/messages.json'
import { ConfigUpdateFields } from './ConfigUpdateFields'
import { fixPath, hostAction, initialConfig, stepType } from '../hostOperations/declarations'
import { HostActionNotice } from '../hostOperations/RegistrationGuidance'
import { group } from '../hostOperations/validate'
import O from '../hostOperations/messages.json'
import { StepLibrary } from './StepLibrary'
import { StepFields } from './StepFields'
import { fieldError, fieldPath, invalidPolicy, UPDATE } from '../stepInputs'
import M from '../stepMessages.json'
import { ComponentPicker } from './ComponentPicker'
import { useStepTypes, type TemplateStep } from '../api'
import { moveItem } from '../util'
import s from '../apps.module.css'
import {
  Button,
  Checkbox,
  EmptyState,
  Field,
  Hint,
  IconButton,
  Input,
  Notice,
  NumberInput,
  Popover,
  PopoverContent,
  PopoverTrigger,
  SectionTitle,
  Select,
  Tag,
  toast,
  useConfirm,
} from '@/kit'

const C = msg.apps.components
const S = msg.apps.editor.steps

export interface StepOrchestratorProps {
  env: string
  /** 和别的内容排在一页里时写标题，“添加步骤”在它右边 */
  title?: string
  steps: TemplateStep[]
  params?: TemplateParam[]
  addHostParam?: (param: TemplateParam) => void
  apiState?: ApiStepState
  onChange: (next: TemplateStep[]) => void
  readOnly?: boolean
  allowInsertComponent?: boolean
  errors?: FieldError[]
}

export function StepOrchestrator({
  env,
  title,
  steps,
  params = [],
  addHostParam,
  apiState,
  onChange,
  readOnly,
  allowInsertComponent = true,
  errors = [],
}: StepOrchestratorProps) {
  const [selectedIdx, setSelectedIdx] = useState<number>()
  const [compOpen, setCompOpen] = useState(false)
  const [menuOpen, setMenuOpen] = useState(false)

  const stepTypes = useStepTypes(env)
  const [search, setSearch] = useState('')
  const registry = stepTypes.isError ? undefined : stepTypes.data
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const canUpdateConfig =
    !perms.error && perms.has('config.item:read') && perms.has('config.item:write')
  const apiReady = apiState && !apiState.problem
  const protectedStep = (st: TemplateStep) =>
    st.type === SEND && (!apiState || !!apiState.guard(st))
  const editor = useRef<HTMLDivElement>(null)
  const width = useElementWidth(editor)
  const panel = useRef<HTMLDivElement>(null)
  const canInsert =
    allowInsertComponent && !readOnly && !perms.error && perms.has('deploy.template:write')

  const typeLabelMap = useMemo(() => {
    const m = new Map<string, string>()
    for (const d of stepTypes.data ?? []) m.set(d.type, d.displayName || d.type)
    return m
  }, [stepTypes.data])
  // 本环境暂不满足条件的类型：原因和去配置的地址
  const reliable = stepTypes.isFetching || stepTypes.isError ? undefined : registry
  const unmet = useMemo(() => {
    const m = new Map<string, { reason: string; fixPath?: string }>()
    for (const d of reliable ?? [])
      if (!d.available)
        m.set(d.type, { reason: d.unavailableReason || S.unmetDefault, fixPath: fixPath(d) })
    return m
  }, [reliable])

  const activeIdx = steps.length === 0 ? -1 : Math.min(selectedIdx ?? 0, steps.length - 1)
  const activeStep = activeIdx >= 0 ? steps[activeIdx] : undefined

  // 与后端 fillStepKeys 一致，移动或增删前固定空标识，避免依赖指向别的步骤。
  const ordered = steps.map((st, i) => (st.key ? st : { ...st, key: `step-${i + 1}` }))
  const requiredBy = new Map<string, string>()
  for (const st of ordered)
    for (const key of st.dependsOn ?? [])
      if (!requiredBy.has(key)) requiredBy.set(key, st.name || st.key)
  const canSwap = (i: number) => {
    const a = ordered[i]
    const b = ordered[i + 1]
    return a && b && !protectedStep(a) && !protectedStep(b) && !b.dependsOn?.includes(a.key)
  }
  const position = selectedIdx === undefined ? steps.length : activeIdx + 1
  const issues = errors.flatMap((e) => {
    const m = /^steps\[(\d+)\](?:\.(.+))?$/.exec(e.field)
    return m ? [{ index: Number(m[1]), path: m[2] || S.name, message: e.message }] : []
  })

  const addStep = (type: string, displayName: string) => {
    if (readOnly) return
    let nextNum = steps.length + 1
    let key = `step-${nextNum}`
    const used = new Set(ordered.map((x) => x.key))
    while (used.has(key)) key = `step-${++nextNum}`
    const created: TemplateStep = {
      key,
      name: displayName || type,
      type,
      dependsOn: [],
      config:
        type === SEND ? initialRequest() : type === UPDATE ? { configs: [] } : initialConfig(type),
      policy: hostAction(type)
        ? { timeoutSeconds: 300 }
        : { retryCount: 0, retryIntervalSeconds: 5, onFailure: 'fail', timeoutSeconds: 600 },
    }
    onChange([...ordered.slice(0, position), created, ...ordered.slice(position)])
    setSelectedIdx(position)
  }

  const insertComponent = (comp: { name: string }, added: TemplateStep[]) => {
    if (!canInsert) return
    onChange([...ordered.slice(0, position), ...added, ...ordered.slice(position)])
    setSelectedIdx(position + added.length - 1)
    setCompOpen(false)
    void toast.success(S.componentInserted(comp.name, added.length))
  }

  const keyReferenced = activeStep && requiredBy.has(ordered[activeIdx].key)
  const updateActive = (patch: Partial<TemplateStep>) => {
    if (activeIdx < 0 || readOnly) return
    const next = steps.map((st, i) => (i === activeIdx ? { ...st, ...patch } : st))
    onChange(next)
  }

  const updatePolicy = (patch: Partial<NonNullable<TemplateStep['policy']>>) => {
    if (!activeStep || readOnly) return
    updateActive({ policy: { ...(activeStep.policy ?? {}), ...patch } })
  }

  const { libraryMenuItems, sharedNotes } = useMemo(() => {
    if (stepTypes.isLoading || stepTypes.isFetching) {
      return {
        libraryMenuItems: [{ key: '_loading', label: msg.common.loading, disabled: true }],
        sharedNotes: [] as { reason: string; href?: string }[],
      }
    }
    if (stepTypes.isError) {
      return {
        libraryMenuItems: [
          { key: '_error', label: S.libraryError, onClick: () => void stepTypes.refetch() },
        ],
        sharedNotes: [] as { reason: string; href?: string }[],
      }
    }
    const term = search.trim().toLowerCase()
    const list = (reliable ?? []).filter(
      (d) =>
        (allowInsertComponent || d.type !== 'addUser') &&
        (d.type !== UPDATE || canUpdateConfig) &&
        (d.type !== SEND || apiReady) &&
        [d.displayName, d.type].some((v) => v?.toLowerCase().includes(term)),
    )
    if (list.length === 0) {
      return {
        libraryMenuItems: [
          { key: '_empty', label: term ? msg.common.noOptions : S.libraryEmpty, disabled: true },
        ],
        sharedNotes: [] as { reason: string; href?: string }[],
      }
    }
    // 同一原因（如“本环境还没有在线的 hiops-agent”）卡住多个类型时，只在最上面说一次，各项只标“待配置”，免得每一项都重复一整句。
    // 顶部提示渲染在非禁用提示区，避免 disabled 菜单项阻断“去配置”链接点击与键盘聚焦。
    const reasonOf = (d: (typeof list)[number]) => d.unavailableReason || S.unmetDefault
    const tally = new Map<string, number>()
    for (const d of list)
      if (!d.available && d.type !== 'sqlTool')
        tally.set(reasonOf(d), (tally.get(reasonOf(d)) ?? 0) + 1)
    const shared = new Set([...tally].filter(([, n]) => n > 1).map(([r]) => r))
    const notes = [...shared].map((reason) => ({
      reason,
      href: list
        .map((d) =>
          !d.available && d.type !== 'sqlTool' && reasonOf(d) === reason ? fixPath(d) : undefined,
        )
        .find(Boolean),
    }))
    const groups = new Map<string, typeof list>()
    for (const d of list) {
      const cat = group(d.type) || d.category || 'other'
      const arr = groups.get(cat) ?? []
      arr.push(d)
      groups.set(cat, arr)
    }
    return {
      sharedNotes: notes,
      libraryMenuItems: [...groups.entries()].map(([cat, items]) => ({
        type: 'group' as const,
        key: cat,
        label: group(items[0].type) ?? labelOf(S.categories, cat, 'apps.stepCategory'),
        children: items.map((d) => {
          const name = d.displayName || d.type
          const href = fixPath(d)
          const available = d.available
          return {
            key: d.type,
            onClick: () => {
              addStep(d.type, name)
              setMenuOpen(false)
            },
            label: available ? (
              name
            ) : d.type !== 'sqlTool' && shared.has(reasonOf(d)) ? (
              <div className="flex min-w-[16rem] items-center justify-between gap-3">
                <span>{name}</span>
                <span className="mt-0.5 text-13 text-warning">{S.unmetShort}</span>
              </div>
            ) : (
              <div className="flex min-w-[16rem] items-center justify-between gap-3">
                <div>
                  <div>{name}</div>
                  <div className="mt-0.5 text-13 text-warning">
                    {d.type === 'sqlTool' ? (
                      <>
                        {d.unavailableReason || S.unmetDefault} {M.sqlSave}
                      </>
                    ) : (
                      S.unmetHint(d.unavailableReason || S.unmetDefault)
                    )}
                  </div>
                </div>
                {href && (
                  <Link
                    to={href}
                    className="whitespace-nowrap text-13 text-foreground"
                    onClick={(ev) => {
                      ev.stopPropagation()
                      setMenuOpen(false)
                    }}
                  >
                    {S.goConfig}
                  </Link>
                )}
              </div>
            ),
          }
        }),
      })),
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [
    reliable,
    stepTypes.isFetching,
    stepTypes.isLoading,
    stepTypes.isError,
    steps,
    canUpdateConfig,
    apiReady,
    search,
    position,
    allowInsertComponent,
    readOnly,
  ])

  const otherStepOpts = ordered
    .slice(0, activeIdx)
    .map((st) => ({ value: st.key, label: `${st.name} (${st.key})` }))

  const descriptor = activeStep && stepType(registry, activeStep.type)
  const fields = descriptor && (descriptor.inputFields ?? [])
  const activeIssues = issues.filter((issue) => issue.index === activeIdx)
  const apiActive = activeStep?.type === SEND
  const configActive = activeStep?.type === UPDATE
  const hostActive = activeStep && hostAction(activeStep.type)
  const singleAttempt = configActive || apiActive || hostActive
  // P-12: steps that run on hosts can set batches, concurrency and tolerance.
  const targetsHosts = !!hostActive || !!descriptor?.targetsHosts
  const locked = readOnly || fields === undefined || (!!activeStep && protectedStep(activeStep))
  const [jump, setJump] = useState<string>()
  useEffect(() => {
    if (jump === undefined) return
    const apiPath =
      apiActive && fieldPath(jump) === 'authType'
        ? 'ruleId'
        : apiActive && fieldPath(jump) === 'body'
          ? 'bodyFields'
          : fieldPath(jump)
    const path = apiPath.replace(/^(configs\[\d+\])\.key$/, '$1.itemId')
    const field = path.split(/[.[\]]/)[0]
    const source = [
      'scriptId',
      'scriptDigest',
      'scriptContent',
      'scriptType',
      'scriptName',
    ].includes(field)
      ? 'script-source'
      : [
            'sqlFile',
            'kittingFile',
            'sqlContent',
            'repositoryFileId',
            'repositoryFileSha256',
          ].includes(field)
        ? 'file-source'
        : field
    const nodes = Array.from(panel.current?.querySelectorAll<HTMLElement>('[data-field]') ?? [])
    const target =
      nodes.find((e) => e.dataset.field === path) ??
      nodes.find((e) => e.dataset.field === source) ??
      panel.current
    target?.scrollIntoView?.({ block: 'center' })
    const control = 'input:not(:disabled),textarea:not(:disabled),button:not(:disabled)'
    ;(
      target?.querySelector<HTMLElement>(control) ??
      target?.closest('[role="group"]')?.querySelector<HTMLElement>(control)
    )?.focus({ preventScroll: true })
    setJump(undefined)
  }, [jump, apiActive])

  return (
    <div ref={editor} className="flex min-w-0 flex-col gap-4">
      {!readOnly && (
        <div className="flex flex-wrap items-center gap-2">
          {title && <h3 className="mr-auto text-15 font-semibold">{title}</h3>}
          <Popover
            open={menuOpen}
            onOpenChange={(next) => {
              setMenuOpen(next)
              if (!next) setSearch('')
            }}
          >
            <PopoverTrigger asChild>
              <Button variant="outline">
                <Plus />
                {S.library}
              </Button>
            </PopoverTrigger>
            <PopoverContent
              align={title ? 'end' : 'start'}
              className="flex w-[min(30rem,85vw)] flex-col gap-2 p-2"
            >
              <Input
                aria-label={O.search}
                placeholder={O.search}
                clearable
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
              {sharedNotes.length > 0 && (
                <div className="flex flex-col gap-2 border-b px-2 pb-2 pt-1">
                  {sharedNotes.map(({ reason, href }) => (
                    <div key={reason} className="flex items-center justify-between gap-3">
                      <div className="mt-0.5 text-13 text-warning">{S.unmetHint(reason)}</div>
                      {href && (
                        <Link
                          to={href}
                          className="whitespace-nowrap text-13 text-foreground"
                          onClick={() => setMenuOpen(false)}
                        >
                          {S.goConfig}
                        </Link>
                      )}
                    </div>
                  ))}
                </div>
              )}
              <StepLibrary items={libraryMenuItems} />
            </PopoverContent>
          </Popover>
          {canInsert && (
            <Button variant="outline" onClick={() => setCompOpen(true)}>
              <Boxes />
              {S.fromComponent}
            </Button>
          )}
        </div>
      )}

      {!readOnly && apiState?.warning && !apiActive && (
        <Notice type="warning" action={<RuleActions state={apiState} />}>
          {apiState.warning}
        </Notice>
      )}
      {!readOnly &&
        apiState?.registered &&
        apiState.problem &&
        !steps.some((st) => st.type === SEND) && (
          <Notice type="info" action={<RuleActions state={apiState} />}>
            {L.api} · {apiState.problem}
          </Notice>
        )}
      {issues.length > 0 && (
        <Notice type="error">
          {issues.map((issue, n) => (
            <div key={n}>
              <Button
                variant="link"
                onClick={() => {
                  setSelectedIdx(issue.index)
                  setJump(issue.path)
                }}
              >
                {C.stepError(issue.index + 1, issue.path)}
              </Button>{' '}
              {issue.message}
            </div>
          ))}
        </Notice>
      )}
      {steps.length === 0 ? (
        <EmptyState title={S.empty} description={allowInsertComponent ? S.emptyDesc : C.addSteps} />
      ) : (
        <div className={s.orchGrid} data-stacked={width > 0 && width < 768 ? '' : undefined}>
          <div className={s.stepList}>
            {ordered.map((st, idx) => (
              <div
                key={`${st.key}-${idx}`}
                className={[
                  s.stepCard,
                  idx === activeIdx ? 'bg-selected hover:bg-selected' : '',
                  st.disable && 'text-muted-foreground',
                ].join(' ')}
              >
                <Button
                  variant="ghost"
                  aria-pressed={idx === activeIdx}
                  className="h-auto min-w-0 flex-1 justify-start gap-2 whitespace-normal p-0 text-left font-normal"
                  onClick={() => setSelectedIdx(idx)}
                >
                  <span className="inline-flex h-[1.5rem] w-[1.5rem] flex-none items-center justify-center rounded bg-fill text-13 font-semibold">
                    {idx + 1}
                  </span>
                  <div className="min-w-0 [overflow-wrap:anywhere]">
                    <div className="font-semibold">{st.name || st.key}</div>
                    {st.sourceComponent && (
                      <div className="text-13 text-muted-foreground">
                        {C.origin(st.sourceComponent.name, st.sourceComponent.revision)}
                      </div>
                    )}
                    {st.disable && <Tag>{C.stepOff}</Tag>}
                    {issues.some((issue) => issue.index === idx) && (
                      <div className="text-13 text-destructive">
                        {issues.find((issue) => issue.index === idx)?.message}
                      </div>
                    )}
                    <div className="text-13 text-muted-foreground">
                      {typeLabelMap.get(st.type) ?? st.type}
                    </div>
                    {registry && !stepType(registry, st.type) && (
                      <div className="text-13 text-destructive">{O.missing}</div>
                    )}
                    {unmet.has(st.type) && (
                      <div className={s.stepWarn}>
                        <TriangleAlert size={12} aria-hidden />
                        <span>{unmet.get(st.type)?.reason}</span>
                      </div>
                    )}
                  </div>
                </Button>
                {!readOnly && !protectedStep(st) && (
                  <div className="flex items-center gap-1">
                    <Button
                      variant="ghost"
                      size="icon-xs"
                      aria-label={S.moveUp}
                      disabled={!canSwap(idx - 1)}
                      onClick={() => {
                        onChange(moveItem(ordered, idx, idx - 1))
                        setSelectedIdx(idx - 1)
                      }}
                    >
                      <ArrowUp />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-xs"
                      aria-label={S.moveDown}
                      disabled={!canSwap(idx)}
                      onClick={() => {
                        onChange(moveItem(ordered, idx, idx + 1))
                        setSelectedIdx(idx + 1)
                      }}
                    >
                      <ArrowDown />
                    </Button>
                    <IconButton
                      danger
                      size="sm"
                      icon={<Trash2 />}
                      label={S.remove}
                      disabled={requiredBy.has(st.key)}
                      tip={
                        requiredBy.has(st.key) ? S.requiredBy(requiredBy.get(st.key)!) : undefined
                      }
                      onClick={async () => {
                        if (
                          st.type === SEND &&
                          !(await confirm({
                            title: L.removeStep,
                            danger: true,
                            okText: msg.common.remove,
                          }))
                        )
                          return
                        const next = ordered.filter((_, i) => i !== idx)
                        onChange(next)
                        const keep = idx < activeIdx ? activeIdx - 1 : activeIdx
                        setSelectedIdx(next.length ? Math.min(keep, next.length - 1) : undefined)
                      }}
                    />
                  </div>
                )}
              </div>
            ))}
          </div>

          {!activeStep ? (
            <EmptyState title={S.selectTip} />
          ) : (
            <div ref={panel} className={s.stepPanel}>
              <SectionTitle
                extra={<Tag>{typeLabelMap.get(activeStep.type) ?? activeStep.type}</Tag>}
              >
                {activeStep.name}
              </SectionTitle>
              {hostActive &&
                fields &&
                (activeStep.type === 'sedProfile' || activeStep.type === 'uncompress') &&
                descriptor?.description && <Hint>{descriptor.description}</Hint>}
              {unmet.has(activeStep.type) && (
                <Notice
                  type="warning"
                  title={unmet.get(activeStep.type)?.reason}
                  action={
                    unmet.get(activeStep.type)?.fixPath ? (
                      <Link to={unmet.get(activeStep.type)!.fixPath!}>{S.goConfig}</Link>
                    ) : undefined
                  }
                >
                  {activeStep.type === 'sqlTool' ? M.sqlSave : S.unmetBody}
                </Notice>
              )}
              {activeStep.type === 'sqlTool' && reliable && descriptor?.available && (
                <Hint>{M.sqlExisting}</Hint>
              )}
              {hostActive && fields && !unmet.has(activeStep.type) && (
                <HostActionNotice env={env} body={O.agent} />
              )}
              <Checkbox
                checked={!!activeStep.disable}
                disabled={locked}
                onChange={(next) => updateActive({ disable: next })}
              >
                {C.disabledStep}
              </Checkbox>
              <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field label={S.name} data-field="name" error={fieldError(activeIssues, 'name')}>
                    <Input
                      aria-label={S.name}
                      disabled={locked}
                      aria-invalid={!!fieldError(activeIssues, 'name')}
                      value={activeStep.name}
                      onChange={(e) => updateActive({ name: e.target.value })}
                    />
                  </Field>
                </div>
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field label={S.key} data-field="key" error={fieldError(activeIssues, 'key')}>
                    <Input
                      aria-label={S.key}
                      disabled={locked || !!activeStep.sourceComponent || keyReferenced}
                      aria-invalid={!!fieldError(activeIssues, 'key')}
                      title={keyReferenced ? C.lockedKeys : undefined}
                      value={activeStep.key}
                      onChange={(e) => updateActive({ key: e.target.value.trim() })}
                    />
                  </Field>
                </div>
              </div>

              <Field
                label={S.dependsOn}
                data-field="dependsOn"
                error={fieldError(activeIssues, 'dependsOn')}
              >
                <Select
                  multiple
                  aria-label={S.dependsOn}
                  disabled={locked}
                  aria-invalid={!!fieldError(activeIssues, 'dependsOn')}
                  value={activeStep.dependsOn ?? []}
                  onChange={(vals) => updateActive({ dependsOn: vals.map(String) })}
                  options={otherStepOpts}
                />
              </Field>

              {stepTypes.isError ? (
                <Notice
                  type="error"
                  action={
                    <Button variant="outline" size="sm" onClick={() => void stepTypes.refetch()}>
                      {msg.common.retry}
                    </Button>
                  }
                >
                  {S.libraryError}
                </Notice>
              ) : stepTypes.isLoading ? (
                <Notice>{msg.common.loading}</Notice>
              ) : apiActive && (!apiState || !fields || readOnly) ? (
                <Notice
                  type="warning"
                  action={!readOnly && apiState && <RuleActions state={apiState} />}
                >
                  {readOnly ? L.readonly : apiState?.guard(activeStep) || L.unsupported}
                </Notice>
              ) : !fields ? (
                <Notice type="warning">{O.missing}</Notice>
              ) : (
                fields.length > 0 && (
                  <>
                    <SectionTitle>{S.configSection}</SectionTitle>
                    {apiActive && apiState ? (
                      <ApiFields
                        key={JSON.stringify([apiState.context, activeIdx, activeStep.key])}
                        step={activeStep}
                        params={params}
                        issues={activeIssues}
                        state={apiState}
                        update={(config) => updateActive({ config })}
                      />
                    ) : configActive ? (
                      <>
                        {!readOnly && !canUpdateConfig && (
                          <Notice type="warning">{M.configDenied}</Notice>
                        )}
                        <ConfigUpdateFields
                          key={JSON.stringify([env, activeIdx, activeStep.key])}
                          env={env}
                          config={activeStep.config ?? {}}
                          params={params}
                          issues={activeIssues}
                          readOnly={locked || !canUpdateConfig}
                          update={(config) => updateActive({ config })}
                        />
                      </>
                    ) : (
                      <StepFields
                        key={JSON.stringify([
                          env,
                          activeIdx,
                          activeStep.type,
                          hostActive && activeStep.key,
                        ])}
                        env={env}
                        step={activeStep}
                        component={!allowInsertComponent}
                        addHostParam={locked ? undefined : addHostParam}
                        params={params}
                        config={activeStep.config ?? {}}
                        fields={fields}
                        issues={activeIssues}
                        readOnly={locked}
                        update={(config) => updateActive({ config })}
                      />
                    )}
                  </>
                )
              )}

              <SectionTitle>{S.policySection}</SectionTitle>
              {singleAttempt && invalidPolicy(activeStep) && (
                <Notice
                  type="warning"
                  action={
                    !locked && (
                      <Button
                        variant="outline"
                        size="sm"
                        onClick={() =>
                          updatePolicy({
                            retryCount: 0,
                            failureTolerancePercent: 0,
                            onFailure: 'fail',
                          })
                        }
                      >
                        {M.fixPolicy}
                      </Button>
                    )
                  }
                >
                  {M.singleAttempt}
                </Notice>
              )}
              <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field
                    label={S.retryCount}
                    data-field="policy.retryCount"
                    error={fieldError(activeIssues, 'policy.retryCount')}
                  >
                    <NumberInput
                      disabled={locked || singleAttempt}
                      aria-invalid={!!fieldError(activeIssues, 'policy.retryCount')}
                      min={0}
                      max={10}
                      value={activeStep.policy?.retryCount ?? 0}
                      onChange={(n) => updatePolicy({ retryCount: Number(n ?? 0) })}
                    />
                  </Field>
                </div>
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field label={S.retryInterval}>
                    <NumberInput
                      disabled={locked || singleAttempt}
                      min={1}
                      max={300}
                      value={activeStep.policy?.retryIntervalSeconds ?? 5}
                      onChange={(n) => updatePolicy({ retryIntervalSeconds: Number(n ?? 5) })}
                    />
                  </Field>
                </div>
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field
                    label={S.timeout}
                    data-field="policy.timeoutSeconds"
                    error={fieldError(activeIssues, 'policy.timeoutSeconds')}
                    help={hostActive ? O.timeout : undefined}
                  >
                    <NumberInput
                      disabled={locked}
                      aria-invalid={!!fieldError(activeIssues, 'policy.timeoutSeconds')}
                      min={hostActive ? undefined : 10}
                      max={hostActive ? undefined : 86400}
                      value={activeStep.policy?.timeoutSeconds ?? (hostActive ? 300 : 600)}
                      onChange={(n) =>
                        updatePolicy({ timeoutSeconds: Number(n ?? (hostActive ? 300 : 600)) })
                      }
                    />
                  </Field>
                </div>
                <div className="col-span-12 min-w-0 lg:col-span-6">
                  <Field label={S.onFailure}>
                    <Select
                      disabled={locked || singleAttempt}
                      value={activeStep.policy?.onFailure === 'continue' ? 'continue' : 'fail'}
                      onChange={(v) => updatePolicy({ onFailure: v })}
                      options={[
                        { value: 'fail', label: S.onFailureFail },
                        { value: 'continue', label: S.onFailureContinue },
                      ]}
                    />
                  </Field>
                </div>
                {targetsHosts && (
                  <>
                    <div className="col-span-12 min-w-0 lg:col-span-6">
                      <Field
                        label={S.batchSize}
                        data-field="policy.batchSize"
                        error={fieldError(activeIssues, 'policy.batchSize')}
                        help={S.batchSizeHint}
                      >
                        <NumberInput
                          disabled={locked}
                          min={0}
                          max={1000}
                          value={activeStep.policy?.batchSize ?? 0}
                          onChange={(n) => updatePolicy({ batchSize: Number(n ?? 0) })}
                        />
                      </Field>
                    </div>
                    <div className="col-span-12 min-w-0 lg:col-span-6">
                      <Field
                        label={S.maxConcurrency}
                        data-field="policy.maxConcurrency"
                        error={fieldError(activeIssues, 'policy.maxConcurrency')}
                        help={S.maxConcurrencyHint}
                      >
                        <NumberInput
                          disabled={locked}
                          min={0}
                          max={1000}
                          value={activeStep.policy?.maxConcurrency ?? 0}
                          onChange={(n) => updatePolicy({ maxConcurrency: Number(n ?? 0) })}
                        />
                      </Field>
                    </div>
                    <div className="col-span-12 min-w-0 lg:col-span-6">
                      <Field
                        label={S.failureTolerance}
                        data-field="policy.failureTolerancePercent"
                        error={fieldError(activeIssues, 'policy.failureTolerancePercent')}
                        help={S.failureToleranceHint}
                      >
                        <NumberInput
                          disabled={locked || singleAttempt}
                          min={0}
                          max={100}
                          value={activeStep.policy?.failureTolerancePercent ?? 0}
                          onChange={(n) =>
                            updatePolicy({ failureTolerancePercent: Number(n ?? 0) })
                          }
                        />
                      </Field>
                    </div>
                    <div className="col-span-12 min-w-0 lg:col-span-6">
                      <Field label={S.toleranceExceeded}>
                        <Checkbox
                          disabled={locked}
                          checked={activeStep.policy?.cancelOthersOnFailure !== false}
                          onChange={(next) => updatePolicy({ cancelOthersOnFailure: next })}
                        >
                          {S.cancelOthers}
                        </Checkbox>
                      </Field>
                    </div>
                  </>
                )}
              </div>
            </div>
          )}
        </div>
      )}

      {canInsert && compOpen && (
        <ComponentPicker
          env={env}
          steps={ordered}
          position={position}
          insert={insertComponent}
          close={() => setCompOpen(false)}
        />
      )}
    </div>
  )
}
