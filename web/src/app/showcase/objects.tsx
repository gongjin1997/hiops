// 组件总览里和“对象”有关的几块：对象图标与分类色、统计卡、用量、对象摘要、拖入文件、抽屉表单
import { useState } from 'react'
import { Pencil } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  FileButton,
  FileDrop,
  Form,
  FormEditor,
  Hint,
  Input,
  KindIcon,
  KindName,
  KindTag,
  ObjectSummary,
  StatRow,
  StatTile,
  StatusTag,
  toast,
  UsageBar,
} from '@/kit'
import type { Kind } from '@/lib/kind'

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
        <KindTag kind="salt" tone="neutral" title={O.unknown} />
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
          initial={{ name: '' }}
          save={(v) => Promise.resolve(v)}
          saved={O.saved}
          onSaved={(v) => void toast.info(v.name)}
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
