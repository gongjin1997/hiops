// 动态分组的编辑：几个条件同时满足，旁边随时看到现在会圈定哪些主机。
import { useEffect, useMemo, useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  errorContent,
  Form,
  FormEditor,
  FormGroup,
  FormSection,
  Hint,
  IconButton,
  Input,
  Loading,
  Notice,
  Select,
  Tag,
  Textarea,
} from '@/kit'
import {
  assetKeys,
  type DynamicGroup,
  type DynamicGroupInput,
  type GroupCondition,
  type Host,
  saveDynamicGroup,
  useGroupPreview,
} from '../api'
import { type Choices, cleanCondition, conditionReady } from './conditions'

const G = msg.assets.groups
const MAX = 10
const PREVIEW = 20
const blank: GroupCondition = { field: 'hostName', op: 'contains', value: '' }

const optionsOf = <V extends string>(labels: Record<V, string>) =>
  Object.entries(labels).map(([value, label]) => ({ value: value as V, label: String(label) }))

export function GroupEditor({
  env,
  record,
  hosts,
  choices,
  onClose,
}: {
  env: string
  record?: DynamicGroup
  hosts: Host[]
  choices: Choices
  onClose: () => void
}) {
  const [form] = Form.useForm<DynamicGroupInput>()
  const initial: DynamicGroupInput = {
    name: record?.name ?? '',
    description: record?.description ?? '',
    conditions: record?.conditions ?? [blank],
  }
  const conditions = (Form.useWatch('conditions', form) ?? initial.conditions) as GroupCondition[]
  return (
    <FormEditor
      title={record ? G.editTitle : G.addTitle}
      size={720}
      form={form}
      initial={initial}
      saved={G.saved}
      invalidate={[assetKeys.groups(env)]}
      onClose={onClose}
      save={(v) =>
        saveDynamicGroup(env, record?.id, {
          name: v.name.trim(),
          description: v.description.trim(),
          conditions: (v.conditions ?? []).map(cleanCondition),
        })
      }
    >
      <FormSection topic="basic">{msg.common.basicInfo}</FormSection>
      <Form.Item
        name="name"
        label={G.name}
        rules={[{ required: true, whitespace: true, message: G.required }]}
      >
        <Input autoFocus={!record} />
      </Form.Item>
      <Form.Item name="description" label={G.description}>
        <Textarea rows={2} />
      </Form.Item>
      <FormSection topic="condition">{G.conditions}</FormSection>
      <p className="mb-3 text-13 text-muted-foreground">{G.conditionsHelp}</p>
      <Form.List name="conditions">
        {(rows, { add, remove }, { errors }) => (
          <div className="flex flex-col">
            {rows.map(({ key, name }, i) => (
              <FormGroup
                key={key}
                title={G.rowTitle(i + 1)}
                extra={
                  <IconButton
                    danger
                    icon={<Trash2 aria-hidden />}
                    label={G.removeCondition(i + 1)}
                    onClick={() => remove(name)}
                  />
                }
              >
                <ConditionRow
                  at={name}
                  condition={conditions[name]}
                  choices={choices}
                  set={(next) => form.setFieldValue(['conditions', name], next)}
                />
              </FormGroup>
            ))}
            <Form.ErrorList errors={errors} />
            <div>
              <Button
                variant="outline"
                size="sm"
                disabled={rows.length >= MAX}
                onClick={() => add(blank)}
              >
                <Plus aria-hidden />
                {G.addCondition}
              </Button>
            </div>
          </div>
        )}
      </Form.List>
      <Preview env={env} conditions={conditions} hosts={hosts} />
    </FormEditor>
  )
}

function ConditionRow({
  at,
  condition,
  choices,
  set,
}: {
  at: number
  condition: GroupCondition | undefined
  choices: Choices
  set: (next: GroupCondition) => void
}) {
  const field = condition?.field ?? 'hostName'
  const options = choices[field]
  return (
    <div className="grid grid-cols-12 gap-x-3">
      <div className="col-span-4 min-w-0 max-md:col-span-7">
        <Form.Item name={[at, 'field']} label={G.field}>
          <Select
            options={optionsOf(G.fields)}
            // 换字段以后原来的值没有意义；能选的字段默认用“是”，要填的默认用“包含”
            onChange={(next) =>
              set({
                field: next as GroupCondition['field'],
                op: choices[next as GroupCondition['field']] ? 'equals' : 'contains',
                value: '',
              })
            }
          />
        </Form.Item>
      </div>
      {field === 'label' && (
        <div className="col-span-3 min-w-0 max-md:col-span-5">
          <Form.Item
            name={[at, 'key']}
            label={G.key}
            rules={[{ required: true, whitespace: true, message: G.keyRequired }]}
          >
            <Input spellCheck={false} />
          </Form.Item>
        </div>
      )}
      <div className="col-span-2 min-w-0 max-md:col-span-5">
        <Form.Item name={[at, 'op']} label={G.op}>
          <Select options={optionsOf(G.ops).filter((o) => !options || o.value !== 'contains')} />
        </Form.Item>
      </div>
      <div
        className={
          field === 'label' ? 'col-span-3 max-md:col-span-7' : 'col-span-6 max-md:col-span-12'
        }
      >
        <Form.Item
          name={[at, 'value']}
          label={G.pattern}
          rules={
            field === 'label'
              ? []
              : [{ required: true, whitespace: true, message: G.valueRequired }]
          }
        >
          {options ? <Select searchable options={options} /> : <Input spellCheck={false} />}
        </Form.Item>
      </div>
    </div>
  )
}

/** 停下输入再查，不逐字请求。 */
function useSettled<T>(value: T, ms = 300): T {
  const text = JSON.stringify(value)
  const [settled, setSettled] = useState(text)
  useEffect(() => {
    const timer = setTimeout(() => setSettled(text), ms)
    return () => clearTimeout(timer)
  }, [text, ms])
  return useMemo(() => JSON.parse(settled) as T, [settled])
}

function Preview({
  env,
  conditions,
  hosts,
}: {
  env: string
  conditions: GroupCondition[]
  hosts: Host[]
}) {
  const ready = conditions.every(conditionReady)
  const settled = useSettled(ready ? conditions.map(cleanCondition) : null)
  const preview = useGroupPreview(env, settled)
  const names = useMemo(() => new Map(hosts.map((h) => [h.id, h.hostName])), [hosts])
  const ids = preview.data?.hostIds ?? []
  return (
    <section
      aria-label={G.preview}
      aria-live="polite"
      className="mt-6 flex flex-col gap-3 rounded-lg border bg-well p-4"
    >
      <div className="flex items-baseline gap-2">
        <h4 className="text-15 font-semibold">{G.preview}</h4>
        {ready && preview.data && <Hint>{G.previewCount(preview.data.total)}</Hint>}
      </div>
      {!ready ? (
        <Hint>{G.previewWait}</Hint>
      ) : preview.error ? (
        <Notice type="error">{errorContent(preview.error)}</Notice>
      ) : !preview.data ? (
        <Loading />
      ) : ids.length === 0 ? (
        <Hint>{G.previewEmpty}</Hint>
      ) : (
        <div className="flex flex-wrap items-center gap-1.5">
          {ids.slice(0, PREVIEW).map((id) => (
            <Tag key={id}>{names.get(id) ?? id}</Tag>
          ))}
          {ids.length > PREVIEW && <Hint>{G.previewMore(ids.length - PREVIEW)}</Hint>}
        </div>
      )}
    </section>
  )
}
