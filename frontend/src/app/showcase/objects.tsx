// 组件总览里要成组看的几块：对象图标、分类标签、分节图标、工具栏、统计、用量、对象摘要、拖入文件、抽屉表单
import { useState } from 'react'
import { Pencil } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  FileButton,
  FileDrop,
  Form,
  FormEditor,
  FormSection,
  Hint,
  Input,
  KindIcon,
  KindName,
  KindTag,
  ObjectSummary,
  OptionCards,
  StatRow,
  StatTile,
  StatusTag,
  Tag,
  Toolbar,
  UsageBar,
} from '@/kit'
import { type Category, hueOf, type Kind } from '@/lib/kind'

const O = msg.showcase.objects
const KINDS = Object.keys(msg.kinds) as Kind[]
const CHARTS = [
  'bg-chart-1',
  'bg-chart-2',
  'bg-chart-3',
  'bg-chart-4',
  'bg-chart-5',
  'bg-chart-6',
  'bg-chart-7',
  'bg-chart-8',
]
const ROW = 'flex flex-wrap items-center gap-2'

export function KindSamples() {
  return (
    <>
      <div className={ROW}>
        {KINDS.map((k) => (
          <span key={k} className="flex flex-col items-center gap-1 text-xs text-muted-foreground">
            <KindIcon kind={k} tile="lg" />
            {msg.kinds[k]}
          </span>
        ))}
      </div>
      <div className={ROW}>
        {KINDS.map((k) => (
          <KindTag key={k} kind={k} />
        ))}
      </div>
      <div className={ROW}>
        <KindTag kind="agent" tone="success" title={O.online} />
        <KindTag kind="agent" tone="error" title={O.offline} />
        <Hint>{O.toneNote}</Hint>
      </div>
      <div className="flex h-8 overflow-hidden rounded-md border">
        {CHARTS.map((c, i) => (
          <span key={c} className={`flex-1 ${c}`} title={`chart-${i + 1}`} />
        ))}
      </div>
    </>
  )
}

/** 分类标签：同一个取值在哪一页都是同一种颜色，没有登记颜色的是灰的 */
const CATEGORY_SAMPLES: [Category, Record<string, string>][] = [
  ['action', msg.delivery.scenario],
  ['execution', msg.ops.execType],
  ['method', { GET: 'GET', POST: 'POST', PUT: 'PUT', PATCH: 'PATCH', DELETE: 'DELETE' }],
  ['level', msg.common.envLevels],
]

export function CategorySamples() {
  return CATEGORY_SAMPLES.map(([category, labels]) => (
    <div key={category} className={ROW}>
      {Object.entries(labels).map(([value, label]) => (
        <Tag key={value} hue={hueOf(category, value)}>
          {label}
        </Tag>
      ))}
    </div>
  ))
}

const SCENARIOS = ['deploy', 'upgrade', 'scaleOut', 'dialingTest', 'rollback'] as const

/** 表单分节和选项卡片的图标 */
export function TopicSamples() {
  const [picked, setPicked] = useState<string>('deploy')
  return (
    <>
      <div className="grid gap-x-6 sm:grid-cols-2 lg:grid-cols-3 [&>h3]:col-span-1 [&>h3]:my-2">
        <FormSection topic="basic">{msg.common.basicInfo}</FormSection>
        <FormSection topic="condition">{O.condition}</FormSection>
        <FormSection topic="schedule">{O.schedule}</FormSection>
      </div>
      <p className="text-13 text-muted-foreground">{O.arrowKeys}</p>
      <OptionCards
        label={O.scenario}
        value={picked}
        onChange={setPicked}
        options={SCENARIOS.map((code) => ({
          value: code,
          topic: code,
          title: msg.delivery.scenario[code],
        }))}
      />
    </>
  )
}

/** 列表工具栏：条件先填着，点“查询”才生效；右边写出现在按什么查 */
export function ToolbarSample() {
  const [q, setQ] = useState('')
  const [state, setState] = useState<string>()
  const [owner, setOwner] = useState('')
  const [range, setRange] = useState<{ range?: string; from?: string; to?: string }>({})
  return (
    <>
      <Toolbar
        inset
        search={{ value: q, onChange: setQ, placeholder: O.search }}
        filters={[
          {
            key: 'state',
            label: O.state,
            value: state,
            onChange: setState,
            options: [
              { value: 'online', label: O.online },
              { value: 'offline', label: O.offline },
            ],
          },
        ]}
        moreFields={[{ key: 'owner', label: O.owner, value: owner, onChange: setOwner }]}
        range={{ ...range, range: range.range, onChange: setRange }}
        onRefresh={() => undefined}
        actions={<Button>{O.add}</Button>}
      />
      <Hint>
        {O.applied}
        {[q, state && O[state as 'online' | 'offline'], owner, range.range]
          .filter(Boolean)
          .join(msg.common.listSep) || msg.common.empty}
      </Hint>
    </>
  )
}

export function ObjectSamples() {
  const [only, setOnly] = useState(false)
  return (
    <>
      <StatRow>
        <StatTile kind="host" label={O.hosts} value={1286} unit={O.unit} to="#" />
        <StatTile tone="error" label={O.offline} value={3} unit={O.unit} sub={O.sub} />
        <StatTile
          label={O.mine}
          value={12}
          unit={O.unit}
          pressed={only}
          onClick={() => setOnly((v) => !v)}
        />
      </StatRow>
      <StatRow area>
        <StatTile label={O.hosts} value={1286} unit={O.unit} sub={O.sub} to="#" />
        <StatTile tone="error" label={O.offline} value={3} unit={O.unit} to="#" />
        <StatTile label={O.mine} value={12} unit={O.unit} />
      </StatRow>
      <div className="grid gap-6 md:grid-cols-2">
        <div className="overflow-hidden rounded-lg border">
          <ObjectSummary
            kind="host"
            name="app-gateway-01"
            meta={<StatusTag tone="success">{O.online}</StatusTag>}
            facts={[
              { label: O.node, value: <KindName kind="module">{O.module}</KindName> },
              { label: O.region, value: <KindName kind="region">{O.east}</KindName> },
            ]}
            actions={
              <Button size="sm" variant="outline">
                <Pencil aria-hidden />
                {O.edit}
              </Button>
            }
          />
        </div>
        <div className="flex flex-col gap-4">
          {[42, 84, 96].map((used) => (
            <UsageBar key={used} used={used} total={100} label={`/data${used}`}>
              {used}%
            </UsageBar>
          ))}
        </div>
      </div>
    </>
  )
}

export function DropSample() {
  const [name, setName] = useState('')
  const pick = (files: File[]) => setName(files.map((f) => f.name).join(msg.common.listSep))
  return (
    <FileDrop onPick={pick} over={msg.sheet.dropHere}>
      <div className="flex flex-col items-center gap-2 text-center text-sm">
        <span className="flex flex-wrap items-center justify-center gap-2">
          {msg.sheet.drop}
          <FileButton size="sm" variant="outline" onPick={(f) => pick([f])}>
            {msg.sheet.pick}
          </FileButton>
        </span>
        <Hint>{name || msg.sheet.accept}</Hint>
      </div>
    </FileDrop>
  )
}

export function EditorSample() {
  const [open, setOpen] = useState(false)
  const [savedName, setSavedName] = useState('')
  const [form] = Form.useForm<{ name: string }>()
  return (
    <>
      <Button variant="outline" onClick={() => setOpen(true)}>
        {O.editor}
      </Button>
      {open && (
        <FormEditor
          title={O.editor}
          form={form}
          initial={{ name: savedName }}
          save={(v) => Promise.resolve(v)}
          saved={O.saved}
          onSaved={(v) => setSavedName(v.name)}
          onClose={() => setOpen(false)}
        >
          <Form.Item name="name" label={O.name} rules={[{ required: true, message: O.required }]}>
            <Input autoFocus />
          </Form.Item>
        </FormEditor>
      )}
    </>
  )
}
