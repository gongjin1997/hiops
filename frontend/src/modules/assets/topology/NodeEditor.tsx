// 新建、编辑业务节点。编辑时可以换上级，下级节点和主机跟着一起走。
import { msg } from '@/i18n'
import { Form, FormEditor, Input, Select, Textarea } from '@/kit'
import { labelOptions } from '@/lib/status'
import { assetKeys, saveTopologyNode, type TopologyNode, type TopologyNodeInput } from '../api'
import { topologyPlaces } from '../places'

const B = msg.assets.topology.business
const below = { business: 'cluster', cluster: 'module', module: 'module' } as const

/** 这个节点和它的全部下级：不能移到自己下面。 */
function subtree(rows: TopologyNode[], id: string): Set<string> {
  const under = rows.filter((n) => n.parentId === id)
  return new Set([id, ...under.flatMap((n) => [...subtree(rows, n.id)])])
}

export function NodeEditor({
  env,
  rows,
  record,
  parent,
  onSaved,
  onClose,
}: {
  env: string
  rows: TopologyNode[]
  /** 不传是新建 */
  record?: TopologyNode
  /** 新建在哪个节点下面，不传是最上层 */
  parent?: TopologyNode
  onSaved?: (id: string) => void
  onClose: () => void
}) {
  const [form] = Form.useForm<TopologyNodeInput>()
  const own = record ? subtree(rows, record.id) : new Set<string>()
  return (
    <FormEditor
      as="modal"
      title={record ? B.editTitle(record.name) : parent ? B.addChildTitle(parent.name) : B.add}
      submitText={record ? msg.common.save : B.add}
      form={form}
      initial={{
        name: record?.name ?? '',
        parentId: record?.parentId || parent?.id || undefined,
        level: record?.level ?? (parent ? below[parent.level] : 'business'),
        description: record?.description ?? '',
      }}
      save={(v) =>
        saveTopologyNode(env, record?.id, {
          name: v.name.trim(),
          parentId: v.parentId ?? '',
          level: v.level,
          description: v.description.trim(),
        })
      }
      saved={record ? B.saved : B.added}
      invalidate={[assetKeys.all(env)]}
      onSaved={(node) => onSaved?.(node.id)}
      onClose={onClose}
    >
      <Form.Item
        name="name"
        label={B.name}
        rules={[{ required: true, whitespace: true, message: B.required }]}
      >
        <Input autoFocus maxLength={64} spellCheck={false} />
      </Form.Item>
      <Form.Item name="parentId" label={B.facts.parent}>
        <Select
          clearable
          searchable
          placeholder={B.root}
          options={topologyPlaces(rows).filter((p) => !own.has(p.value))}
        />
      </Form.Item>
      <Form.Item name="level" label={B.level}>
        <Select options={labelOptions(B.levels)} />
      </Form.Item>
      <Form.Item name="description" label={B.description}>
        <Textarea rows={2} maxLength={500} />
      </Form.Item>
    </FormEditor>
  )
}
