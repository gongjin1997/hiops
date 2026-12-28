// 新建、编辑区域规则。写了的几种条件要同时满足：网段、主机名各有一个对上，标签全部对上。
import { msg } from '@/i18n'
import { Form, FormEditor, FormSection, Input, NumberInput, Select, Switch, Textarea } from '@/kit'
import { assetKeys, type RegionRule, saveRegionRule } from '../api'
import { labelLines, readLabels } from '../hosts/labels'
import type { Targets } from './targets'

const R = msg.assets.topology.rules

interface Values {
  name: string
  priority?: number
  enabled: boolean
  cidrs: string
  hostnamePatterns: string
  labels: string
  targetRegion?: string
  targetSecurityZone?: string
  targetTopologyNode?: string
  description: string
}

// 空行原样提交：服务端跳过它们，报错里的“第几项”就和输入框里的行号一致
const lines = (text: string) => text.split(/\r?\n/).map((line) => line.trim())

const fail = (text: string | undefined) =>
  text ? Promise.reject(new Error(text)) : Promise.resolve()

/** 服务端按 cidrs[2]、labels.env 报错，页面上是一整个输入框。 */
const fieldOf = (field: string) => /^(cidrs|hostnamePatterns|labels)\b/.exec(field)?.[1] ?? field

export function RuleEditor({
  env,
  record,
  targets,
  onClose,
}: {
  env: string
  record?: RegionRule
  targets: Targets
  onClose: () => void
}) {
  const [form] = Form.useForm<Values>()
  const any = (keys: (keyof Values)[], text: string) => () =>
    fail(keys.some((k) => String(form.getFieldValue(k) ?? '').trim()) ? undefined : text)
  return (
    <FormEditor
      title={record ? R.editTitle : R.addTitle}
      form={form}
      initial={{
        name: record?.name ?? '',
        priority: record?.priority ?? 100,
        enabled: record?.enabled !== false,
        cidrs: record?.cidrs?.join('\n') ?? '',
        hostnamePatterns: record?.hostnamePatterns?.join('\n') ?? '',
        labels: labelLines(record?.labels),
        targetRegion: record?.targetRegion || undefined,
        targetSecurityZone: record?.targetSecurityZone || undefined,
        targetTopologyNode: record?.targetTopologyNode || undefined,
        description: record?.description ?? '',
      }}
      save={(v) =>
        saveRegionRule(env, record?.id, {
          name: v.name.trim(),
          priority: v.priority || 100,
          enabled: v.enabled,
          cidrs: lines(v.cidrs),
          hostnamePatterns: lines(v.hostnamePatterns),
          labels: readLabels(v.labels).labels,
          targetRegion: v.targetRegion ?? '',
          targetSecurityZone: v.targetSecurityZone ?? '',
          targetTopologyNode: v.targetTopologyNode ?? '',
          description: v.description.trim(),
        })
      }
      saved={R.saved}
      fieldMap={fieldOf}
      invalidate={[assetKeys.regionRules(env)]}
      onClose={onClose}
    >
      <FormSection topic="basic">{msg.common.basicInfo}</FormSection>
      <Form.Item
        name="name"
        label={R.name}
        rules={[{ required: true, whitespace: true, message: R.required }]}
      >
        <Input autoFocus={!record} maxLength={128} />
      </Form.Item>
      <Form.Item
        name="priority"
        label={R.priority}
        extra={R.priorityHelp}
        rules={[{ type: 'integer', min: 1, max: 100000, message: R.priorityRange }]}
      >
        <NumberInput clampOnBlur={false} />
      </Form.Item>
      <Form.Item name="enabled" label={R.enabled} valuePropName="checked">
        <Switch />
      </Form.Item>
      <FormSection topic="condition">{R.condition}</FormSection>
      <p className="mb-3 text-13 text-muted-foreground">{R.conditionHelp}</p>
      <Form.Item
        name="cidrs"
        label={R.cidrs}
        extra={R.cidrsHelp}
        dependencies={['hostnamePatterns', 'labels']}
        rules={[{ validator: any(['cidrs', 'hostnamePatterns', 'labels'], R.needCondition) }]}
      >
        <Textarea rows={3} spellCheck={false} />
      </Form.Item>
      <Form.Item name="hostnamePatterns" label={R.patterns} extra={R.patternsHelp}>
        <Textarea rows={3} spellCheck={false} />
      </Form.Item>
      <Form.Item
        name="labels"
        label={R.labels}
        extra={R.labelsHelp}
        rules={[{ validator: (_, text?: string) => fail(readLabels(text).problem) }]}
      >
        <Textarea rows={2} spellCheck={false} />
      </Form.Item>
      <FormSection topic="target">{R.cols.target}</FormSection>
      <Form.Item
        name="targetRegion"
        label={R.region}
        dependencies={['targetSecurityZone', 'targetTopologyNode']}
        rules={[
          {
            validator: any(
              ['targetRegion', 'targetSecurityZone', 'targetTopologyNode'],
              R.needTarget,
            ),
          },
        ]}
      >
        <Select clearable searchable placeholder={R.keep} options={targets.regions} />
      </Form.Item>
      <Form.Item name="targetSecurityZone" label={R.zone}>
        <Select clearable searchable placeholder={R.keep} options={targets.zones} />
      </Form.Item>
      <Form.Item name="targetTopologyNode" label={R.node}>
        <Select clearable searchable placeholder={R.keep} options={targets.nodes} />
      </Form.Item>
      <Form.Item name="description" label={R.description}>
        <Textarea rows={2} maxLength={500} />
      </Form.Item>
    </FormEditor>
  )
}
