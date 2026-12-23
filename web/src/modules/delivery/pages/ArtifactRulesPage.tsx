// 制品规则（docs/design/页面设计.md 7.10，P2 主从页）：左栏规则组（侧栏列表，组的编辑、删除在组的“更多”菜单里），
// 右栏一行工具栏（搜索、刷新、新建规则）和规则表；路径列等宽换行显示全文，不截断。
import { useEffect, useMemo, useRef, useState, type RefObject } from 'react'

import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import {
  deleteArtifactRule,
  deleteArtifactRuleset,
  deliveryKeys,
  saveArtifactRule,
  saveArtifactRuleset,
  useArtifactRules,
  useArtifactRulesets,
  type ArtifactRule,
  type ArtifactRuleset,
} from '../api'
import {
  findInvalidRuleVariableField,
  parseArtifactRuleVariables,
  parseVariableNames,
  RULE_VARIABLES_MAX,
  serializeArtifactRuleVariables,
  unresolvedRuleVariables,
  type ArtifactRuleVariableDraft,
} from '../util'
import {
  Button,
  type Column,
  DataTable,
  EmptyState,
  Form,
  FormDrawer,
  FormGroup,
  FormSection,
  Hint,
  IconButton,
  Input,
  Mono,
  RowActions,
  Select,
  SideList,
  SplitPanel,
  StatusDot,
  Textarea,
  useConfirm,
} from '@/kit'

const R = msg.delivery.rules
const BASE_SCOPE_OPTIONS = Object.entries(R.varScopes).map(([value, label]) => ({ value, label }))
const BASE_SCOPE_VALUES = new Set(Object.keys(R.varScopes))

/** 解析规则列表展示名：保留用户自定义中文名，仅在历史或导入的内置规则缺中文名时回退内置中文名。 */
function resolveRuleDisplayName(rule: Pick<ArtifactRule, 'name' | 'nameCn'>): {
  label: string
  tip: string
  builtinCn: string
} {
  const en = rule.name?.trim() ?? ''
  const rawCn = rule.nameCn?.trim() ?? ''
  const builtinCn =
    en && Object.prototype.hasOwnProperty.call(R.builtinNames, en) ? R.builtinNames[en] : ''
  const cn = rawCn && rawCn !== en ? rawCn : builtinCn || rawCn
  const label = cn || en || msg.common.empty
  const tip = cn && en && en !== cn ? msg.common.withNote(cn, en) : label
  return { label, tip, builtinCn }
}

/** 将规则变量列表转为列表只读列的中文摘要与悬停原值对照，避免在列表列直接露出内部变量编码。 */
function formatRuleVariableCell(declared: string[]): { text: string; title?: string } {
  if (declared.length === 0) return { text: '' }
  const known: string[] = []
  const knownSeen = new Set<string>()
  const custom: string[] = []
  const tips: string[] = []
  for (const name of declared) {
    const label = Object.prototype.hasOwnProperty.call(R.varLabels, name) ? R.varLabels[name] : ''
    if (label) {
      if (!knownSeen.has(label)) {
        knownSeen.add(label)
        known.push(label)
      }
      tips.push(msg.common.withNote(label, name))
    } else {
      custom.push(name)
      tips.push(msg.common.withNote(R.varCustom, name))
    }
  }
  const parts = [...known]
  if (custom.length > 0) {
    parts.push(
      parts.length > 0
        ? R.varCustomCount(custom.length)
        : custom.length > 1
          ? R.varCustomOnlyCount(custom.length)
          : R.varCustom,
    )
  }
  return {
    text: parts.join(msg.common.listSep),
    title: tips.join(msg.common.listSep),
  }
}

interface RuleFormValues {
  name: string
  nameCn: string
  storageRule: string
  registryRule: string
  variables: ArtifactRuleVariableDraft[]
}

/** 在 Form.List 行内无 DOM 保留未在界面展开的既有有效字段，增删与提交时不丢失。 */
function HiddenExtra() {
  return null
}

function RuleVariablesEditor({
  pending,
  addVarRef,
}: {
  pending: boolean
  addVarRef: RefObject<HTMLButtonElement | null>
}) {
  const form = Form.useFormInstance<RuleFormValues>()
  const watchedVars = Form.useWatch('variables', form) as ArtifactRuleVariableDraft[] | undefined

  return (
    <>
      <FormSection>{R.vars}</FormSection>
      <div className="flex flex-col gap-4">
        <Hint>{R.varsHelp}</Hint>
        <Form.List name="variables">
          {(fields, { add, remove }, { errors }) => (
            <div className="flex flex-col">
              {fields.length === 0 && <Hint>{R.varEmpty}</Hint>}
              {fields.map(({ key, name }, index) => {
                const row = watchedVars?.[name]
                const rowName = row?.varname?.trim() || undefined
                const rowScope = row?.scope?.trim()
                const scopeOptions =
                  rowScope && !BASE_SCOPE_VALUES.has(rowScope)
                    ? [...BASE_SCOPE_OPTIONS, { value: rowScope, label: rowScope }]
                    : BASE_SCOPE_OPTIONS
                return (
                  <FormGroup
                    key={key}
                    title={R.varGroupTitle(index + 1, rowName)}
                    extra={
                      <IconButton
                        danger
                        icon={<Trash2 aria-hidden />}
                        label={R.varRemove(index + 1, rowName)}
                        onClick={() => remove(name)}
                      />
                    }
                  >
                    <Form.Item name={[name, 'extra']} noStyle>
                      <HiddenExtra />
                    </Form.Item>
                    <div className="grid grid-cols-12 gap-x-6">
                      <div className="col-span-12 min-w-0 lg:col-span-6">
                        <Form.Item
                          name={[name, 'varname']}
                          label={R.varName}
                          rules={[{ required: true, whitespace: true }]}
                        >
                          <Input placeholder={R.varNamePlaceholder} spellCheck={false} />
                        </Form.Item>
                      </div>
                      <div className="col-span-12 min-w-0 lg:col-span-6">
                        <Form.Item
                          name={[name, 'mapfield']}
                          label={R.varMapField}
                          rules={[{ required: true, whitespace: true }]}
                        >
                          <Input placeholder={R.varMapFieldPlaceholder} spellCheck={false} />
                        </Form.Item>
                      </div>
                      <div className="col-span-12 min-w-0 lg:col-span-6">
                        <Form.Item name={[name, 'splitrule']} label={R.varSplitRule}>
                          <Input placeholder={R.varSplitRulePlaceholder} spellCheck={false} />
                        </Form.Item>
                      </div>
                      <div className="col-span-12 min-w-0 lg:col-span-6">
                        <Form.Item name={[name, 'scope']} label={R.varScope}>
                          <Select
                            clearable
                            placeholder={R.varScopePlaceholder}
                            options={scopeOptions}
                          />
                        </Form.Item>
                      </div>
                    </div>
                  </FormGroup>
                )
              })}
              {errors.length > 0 && <Form.ErrorList errors={errors} />}
              <Button
                variant="dashed"
                className="w-full"
                ref={addVarRef}
                disabled={pending || fields.length >= RULE_VARIABLES_MAX}
                aria-invalid={errors.length > 0 || undefined}
                onClick={() => add({ varname: '', mapfield: '', splitrule: '' })}
              >
                <Plus aria-hidden />
                {R.varAdd}
              </Button>
            </div>
          )}
        </Form.List>
      </div>
    </>
  )
}

export function ArtifactRulesPage() {
  const env = useRequiredEnvId()
  const perms = usePermissions(env)
  const canWrite = perms.has('delivery.rule:write')
  const confirm = useConfirm()

  const [setQ, setSetQ] = useState('')
  const [ruleQ, setRuleQ] = useState('')
  const [selectedId, setSelectedId] = useState<string>('')
  const [editSet, setEditSet] = useState<ArtifactRuleset | 'new' | null>(null)
  const [editRule, setEditRule] = useState<ArtifactRule | 'new' | null>(null)
  const [setForm] = Form.useForm<{ name: string; description: string }>()
  const [ruleForm] = Form.useForm<RuleFormValues>()
  const addVarRef = useRef<HTMLButtonElement>(null)

  const sets = useArtifactRulesets(env)
  const filteredSets = useMemo(() => {
    const kw = setQ.trim().toLowerCase()
    return (sets.data ?? []).filter(
      (x) => !kw || x.name.toLowerCase().includes(kw) || x.description.toLowerCase().includes(kw),
    )
  }, [sets.data, setQ])

  const activeSetId = selectedId || filteredSets[0]?.id || ''
  const activeSet = (sets.data ?? []).find((x) => x.id === activeSetId)
  const rules = useArtifactRules(env, activeSetId || undefined)
  const shownRules = useMemo(() => {
    const kw = ruleQ.trim().toLowerCase()
    if (!kw) return rules.data ?? []
    return (rules.data ?? []).filter((r) => {
      const display = resolveRuleDisplayName(r)
      return [r.name, r.nameCn, display.label, r.storageRule, r.registryRule].some((v) =>
        (v ?? '').toLowerCase().includes(kw),
      )
    })
  }, [rules.data, ruleQ])

  const setInitialValues = useMemo(
    () =>
      editSet && editSet !== 'new'
        ? { name: editSet.name, description: editSet.description }
        : { name: '', description: '' },
    [editSet],
  )
  const ruleInitialValues = useMemo<RuleFormValues>(() => {
    if (!editRule || editRule === 'new') {
      return { name: '', nameCn: '', storageRule: '', registryRule: '', variables: [] }
    }
    const display = resolveRuleDisplayName(editRule)
    return {
      name: editRule.name,
      nameCn:
        editRule.nameCn?.trim() && editRule.nameCn.trim() !== editRule.name.trim()
          ? editRule.nameCn
          : display.builtinCn || editRule.nameCn,
      storageRule: editRule.storageRule,
      registryRule: editRule.registryRule,
      variables: parseArtifactRuleVariables(editRule.variables),
    }
  }, [editRule])

  useEffect(() => {
    if (!editSet) return
    setForm.resetFields()
    setForm.setFieldsValue(setInitialValues)
  }, [editSet, setForm, setInitialValues])

  useEffect(() => {
    if (!editRule) return
    ruleForm.resetFields()
    ruleForm.setFieldsValue(ruleInitialValues)
  }, [editRule, ruleForm, ruleInitialValues])

  const saveSet = useAction(
    (v: { name: string; description: string }) =>
      saveArtifactRuleset(env, editSet && editSet !== 'new' ? editSet.id : undefined, v),
    {
      invalidate: [deliveryKeys.rulesets(env)],
      success: R.saved,
      form: setForm,
      onSuccess: (created) => {
        setEditSet(null)
        if (created?.id) setSelectedId(created.id)
      },
    },
  )
  const delSet = useAction((id: string) => deleteArtifactRuleset(env, id), {
    invalidate: [deliveryKeys.rulesets(env)],
    success: R.deleted,
    onSuccess: () => setSelectedId(''),
  })
  const saveRule = useAction(
    (v: RuleFormValues) =>
      saveArtifactRule(env, editRule && editRule !== 'new' ? editRule.id : undefined, {
        rulesetId: activeSetId,
        name: v.name.trim(),
        nameCn: v.nameCn.trim(),
        storageRule: v.storageRule.trim(),
        registryRule: (v.registryRule ?? '').trim(),
        variables: serializeArtifactRuleVariables(v.variables),
      }),
    {
      invalidate: [deliveryKeys.rules(env, activeSetId)],
      success: R.saved,
      form: ruleForm,
      fieldMap: (field) => {
        if (field !== 'variables') return undefined
        const rows = ruleForm.getFieldValue('variables') as ArtifactRuleVariableDraft[] | undefined
        const invalid = findInvalidRuleVariableField(rows)
        if (invalid) return invalid
        if (Array.isArray(rows) && rows.length > 0 && rows.length <= RULE_VARIABLES_MAX) {
          return ['variables', 0, 'varname']
        }
        return ['variables']
      },
      onSuccess: () => setEditRule(null),
    },
  )
  const delRule = useAction((id: string) => deleteArtifactRule(env, id), {
    invalidate: [deliveryKeys.rules(env, activeSetId)],
    success: R.deleted,
  })

  useEffect(() => {
    if (!editRule || saveRule.isPending || !isApiError(saveRule.error)) return
    const listErrors = ruleForm.getFieldError(['variables'])
    if (listErrors.length === 0) return
    const hasMountedFieldError = ruleForm
      .getFieldsError()
      .some(
        (entry) =>
          entry.errors.length > 0 &&
          !(entry.name.length === 1 && entry.name[0] === 'variables') &&
          ruleForm.getFieldInstance(entry.name as never) != null,
      )
    if (!hasMountedFieldError) {
      addVarRef.current?.focus()
    }
  }, [editRule, saveRule.error, saveRule.isPending, ruleForm])

  const openNewSet = () => setEditSet('new')
  const openEditSet = (rs: ArtifactRuleset) => setEditSet(rs)
  const openNewRule = () => setEditRule('new')
  const openEditRule = (r: ArtifactRule) => setEditRule(r)

  // 单元格单行（DESIGN.md 5.6）：路径放不下时省略，悬停看全文；有未配置的变量时参数替换列先标出来
  const cols: Column<ArtifactRule>[] = [
    {
      key: 'cn',
      title: R.ruleCols.name,
      width: 152,
      render: (_, r) => {
        const { label, tip } = resolveRuleDisplayName(r)
        return <span title={tip}>{label}</span>
      },
    },
    {
      key: 'st',
      title: R.ruleCols.storePath,
      render: (_, r) =>
        r.storageRule ? (
          <span title={r.storageRule}>
            <Mono>{r.storageRule}</Mono>
          </span>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'rg',
      title: R.ruleCols.registryPath,
      render: (_, r) =>
        r.registryRule ? (
          <span title={r.registryRule}>
            <Mono>{r.registryRule}</Mono>
          </span>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'vars',
      title: R.ruleCols.replace,
      width: 128,
      render: (_, r) => {
        const declared = parseVariableNames(r.variables)
        const missing = unresolvedRuleVariables(r.storageRule, r.registryRule, declared)
        const formatted = formatRuleVariableCell(declared)
        const tip =
          missing.length > 0
            ? [R.unresolvedTitle(missing), formatted.title]
                .filter(Boolean)
                .join(msg.common.titleSep)
            : formatted.title
        return (
          <span title={tip}>
            {missing.length > 0 ? (
              <StatusDot tone="warning">{R.unresolved}</StatusDot>
            ) : (
              formatted.text || msg.common.empty
            )}
          </span>
        )
      },
    },
    {
      key: 'ops',
      title: R.ruleCols.actions,
      width: 112,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite
              ? { key: 'ed', label: msg.common.edit, onClick: () => openEditRule(r) }
              : false,
            canWrite
              ? {
                  key: 'del',
                  label: msg.common.delete,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: R.deleteRuleTitle(resolveRuleDisplayName(r).label),
                      content: R.deleteBody,
                      okText: msg.common.delete,
                      danger: true,
                      onOk: () => delRule.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  const deleteSet = (rs: ArtifactRuleset) =>
    void confirm({
      title: R.deleteSetTitle(rs.name),
      content: R.deleteBody,
      okText: msg.common.delete,
      danger: true,
      onOk: () => delSet.mutateAsync(rs.id),
    })

  return (
    <>
      <SplitPanel
        side={
          <SideList
            label={R.setsLabel}
            search={{ value: setQ, onChange: setSetQ, placeholder: R.search }}
            groups={[
              {
                items: filteredSets.map((rs) => ({
                  key: rs.id,
                  label: rs.name,
                  hint: rs.description || undefined,
                  title: rs.description ? msg.common.withNote(rs.name, rs.description) : rs.name,
                  menu: canWrite
                    ? [
                        { key: 'edit', label: R.editSet, onClick: () => openEditSet(rs) },
                        {
                          key: 'delete',
                          label: msg.common.delete,
                          danger: true,
                          onClick: () => deleteSet(rs),
                        },
                      ]
                    : undefined,
                })),
              },
            ]}
            selected={activeSetId}
            onSelect={setSelectedId}
            empty={setQ ? R.noSetMatch : R.noSet}
            create={canWrite ? { label: R.newSet, onClick: openNewSet } : undefined}
          />
        }
      >
        {!activeSet ? (
          <EmptyState
            title={R.empty}
            description={R.emptyDesc}
            action={
              canWrite ? (
                <Button onClick={openNewSet}>
                  <Plus aria-hidden />
                  {R.newSet}
                </Button>
              ) : undefined
            }
          />
        ) : (
          <>
            <DataTable<ArtifactRule>
              id="delivery.artifactRules"
              variant="bare"
              toolbar={{
                search: { value: ruleQ, onChange: setRuleQ, placeholder: R.ruleSearch },
                updatedAt: rules.dataUpdatedAt,
                onRefresh: () => void rules.refetch(),
                refreshing: rules.isFetching,
                actions: canWrite ? (
                  <Button onClick={openNewRule}>
                    <Plus aria-hidden />
                    {R.newRule}
                  </Button>
                ) : undefined,
              }}
              columns={cols}
              data={shownRules}
              rowKey={(r) => r.id}
              query={rules}
              empty={{
                title: R.rulesEmpty,
                description: activeSet.description || R.emptyDesc,
                action: canWrite ? (
                  <Button onClick={openNewRule}>
                    <Plus aria-hidden />
                    {R.newRule}
                  </Button>
                ) : undefined,
              }}
              noMatch={ruleQ ? { title: R.noRuleMatch, onClear: () => setRuleQ('') } : false}
            />
          </>
        )}
      </SplitPanel>
      <FormDrawer
        open={editSet !== null}
        title={editSet === 'new' ? R.newSet : R.editSet}
        size={480}
        submitting={saveSet.isPending}
        onClose={() => {
          saveSet.reset()
          setEditSet(null)
        }}
        onSubmit={() => setForm.submit()}
      >
        <Form
          form={setForm}
          initialValues={setInitialValues}
          scrollToFirstError={{ focus: true, block: 'center' }}
          onFinish={(v) =>
            saveSet.mutate({ name: v.name.trim(), description: (v.description ?? '').trim() })
          }
        >
          <Form.Item name="name" label={R.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={R.description}>
            <Textarea rows={3} />
          </Form.Item>
        </Form>
      </FormDrawer>
      <FormDrawer
        open={editRule !== null}
        title={editRule === 'new' ? R.newRule : R.editRule}
        size={720}
        submitting={saveRule.isPending}
        onClose={() => {
          saveRule.reset()
          setEditRule(null)
        }}
        onSubmit={() => ruleForm.submit()}
      >
        <Form
          form={ruleForm}
          initialValues={ruleInitialValues}
          scrollToFirstError={{ focus: true, block: 'center' }}
          onValuesChange={(changed) => {
            if ('variables' in changed && ruleForm.getFieldError(['variables']).length > 0) {
              ruleForm.setFields([{ name: ['variables'], errors: [] }])
            }
          }}
          onFinish={(v) => saveRule.mutate(v)}
        >
          <Form.Item name="name" label={R.nameEn} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="nameCn" label={R.nameCn} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="storageRule" label={R.storePath} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="registryRule" label={R.registryPath}>
            <Input />
          </Form.Item>
          <RuleVariablesEditor pending={saveRule.isPending} addVarRef={addVarRef} />
        </Form>
      </FormDrawer>
    </>
  )
}
