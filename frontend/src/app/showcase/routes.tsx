// /console/components 组件总览：公共组件和它们的状态，改样式以后在这里核对。只给平台管理员看。
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Download, MoreHorizontal, Plus } from 'lucide-react'
import { MiniBars } from '@/domain/Chart/MiniCharts'
import { TimeSeries } from '@/domain/Chart/TimeSeries'
import { HexGrid, type HexItem } from '@/domain/Hex/HexGrid'
import { Logo } from '@/domain/Logo/Logo'
import { msg } from '@/i18n'
import { ApiError } from '@/lib/request/errors'
import {
  ActionMenu,
  Avatar,
  Button,
  ActorTime,
  Person,
  Bytes,
  Checkbox,
  type Column,
  CopyText,
  CreateButton,
  DataTable,
  DateTimePicker,
  DescriptionList,
  Drawer,
  FormDrawer,
  Duration,
  EmptyState,
  ErrorState,
  Field,
  ForbiddenState,
  PageState,
  IconButton,
  NameLink,
  Input,
  LOADED,
  Loading,
  Modal,
  NoMatchState,
  Notice,
  FailureNotice,
  NumberInput,
  Panel,
  PanelReason,
  PasswordInput,
  RowActions,
  rowExpansion,
  SectionNav,
  SideList,
  SplitPanel,
  Segmented,
  Select,
  StatusDot,
  StatusTag,
  Switch,
  Textarea,
  Time,
  toast,
  useConfirm,
} from '@/kit'
import { useMe } from '@/lib/auth'
import { usePageCrumbs } from '@/lib/page/meta'
import { useSearchParams } from '@/lib/router'
import {
  CategorySamples,
  DropSample,
  EditorSample,
  KindSamples,
  ObjectSamples,
  ToolbarSample,
  TopicSamples,
} from './objects'

const T = msg.showcase
const SWATCH: [string, string][] = [
  ['background', 'bg-background'],
  ['card', 'bg-card'],
  ['well', 'bg-well'],
  ['area', 'bg-area'],
  ['fill', 'bg-fill'],
  ['selected', 'bg-selected'],
  ['border', 'bg-border'],
  ['control', 'bg-control'],
  ['foreground', 'bg-foreground'],
  ['muted-foreground', 'bg-muted-foreground'],
  ['check', 'bg-check'],
  ['primary', 'bg-primary'],
  ['success', 'bg-success'],
  ['info', 'bg-info'],
  ['warning', 'bg-warning'],
  ['destructive', 'bg-destructive'],
]
const TONES = Object.entries(T.tones) as [keyof typeof T.tones, string][]
const AT = '2026-12-01T08:30:00Z'

interface Row {
  id: string
  tone: keyof typeof T.tones
  owner: string
}
const ROWS: Row[] = TONES.map(([tone], i) => ({
  id: `web-0${i + 1}`,
  tone,
  owner: i % 2 ? T.table.owner2 : T.table.owner1,
}))

const OLDER_ROWS = ROWS.map((row, i) => ({
  ...row,
  id: `web-${String(ROWS.length + i + 1).padStart(2, '0')}`,
}))

const CRUMBS: never[] = []

const HOURS = Array.from({ length: 24 }, (_, i) => `${String(i).padStart(2, '0')}:00`)
const wave = (seed: number) =>
  HOURS.map((_, i) =>
    Math.round(38 + seed * 9 + Math.sin((i + seed * 3) / 3.2) * 16 + (i === 15 ? 18 : 0)),
  )
const HEX = [18, 11, 7].map((count, g) => ({
  key: String(g),
  name: T.charts.group.replace('{n}', String(g + 1)),
  items: Array.from({ length: count }, (_, i): HexItem => ({
    id: `${g}-${i}`,
    name: `app${g + 1}-${String(i + 1).padStart(2, '0')}`,
    state: i === 4 ? 'warn' : i === 9 && g === 1 ? 'err' : 'ok',
  })),
}))

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Panel title={title} height="fit">
      <div className="flex flex-col gap-4 pt-1">{children}</div>
    </Panel>
  )
}
const Line = ({ children }: { children: ReactNode }) => (
  <div className="flex flex-wrap items-center gap-2">{children}</div>
)

function Overlays() {
  const confirm = useConfirm()
  const choice = useRef<AbortController | null>(null)
  useEffect(() => () => choice.current?.abort(), [])
  const [open, setOpen] = useState<'modal' | 'drawer' | 'table'>()
  const [older, setOlder] = useState(false)
  const O = T.overlay
  const [draft, setDraft] = useState('')
  return (
    <Line>
      <Button variant="outline" onClick={() => setOpen('modal')}>
        {O.modal}
      </Button>
      <Button
        variant="outline"
        onClick={() => {
          setDraft('')
          setOpen('drawer')
        }}
      >
        {O.drawer}
      </Button>
      <Button
        variant="outline"
        onClick={() => {
          choice.current?.abort()
          choice.current = new AbortController()
          void confirm({
            signal: choice.current.signal,
            title: O.confirmTitle,
            content: O.confirmBody,
            okText: T.buttons.danger,
            danger: true,
          }).then((ok) => ok && toast.success(O.confirmed))
        }}
      >
        {O.confirm}
      </Button>
      <Button
        variant="outline"
        onClick={() => {
          setOlder(false)
          setOpen('table')
        }}
      >
        {O.tableDrawer}
      </Button>
      <Drawer
        open={open === 'table'}
        title={O.tableDrawer}
        size={960}
        flush
        onClose={() => setOpen(undefined)}
      >
        <DataTable<Row>
          variant="drawer"
          columns={[
            { key: 'host', title: T.table.host, dataIndex: 'id' },
            { key: 'owner', title: T.table.owner, dataIndex: 'owner' },
          ]}
          cursor={{
            hasPrev: older,
            hasNext: !older,
            onPrev: () => setOlder(false),
            onNext: () => setOlder(true),
          }}
          data={older ? OLDER_ROWS : ROWS}
          rowKey={(r) => r.id}
          query={LOADED}
          empty={{ title: T.table.empty }}
        />
      </Drawer>
      <EditorSample />
      <Button
        variant="outline"
        onClick={() =>
          toast.success({
            content: O.saved,
            action: { label: T.buttons.ghost, onClick: () => setOpen('modal') },
          })
        }
      >
        {O.toast}
      </Button>
      <Modal
        open={open === 'modal'}
        title={O.modal}
        onClose={() => setOpen(undefined)}
        onOk={() => setOpen(undefined)}
      >
        {O.body}
      </Modal>
      <FormDrawer
        open={open === 'drawer'}
        title={O.drawer}
        size={480}
        dirty={!!draft}
        submitDisabled={!draft.trim()}
        onClose={() => setOpen(undefined)}
        onSubmit={() => {
          setOpen(undefined)
          toast.success(O.saved)
        }}
      >
        <Field required label={T.fields.name} help={O.draftHelp}>
          <Input
            aria-label={T.fields.name}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
          />
        </Field>
      </FormDrawer>
    </Line>
  )
}

const HOSTS = Array.from({ length: 24 }, (_, i) => {
  const name = 'web-' + String(i + 1).padStart(2, '0')
  return { key: name, label: name, hint: ROWS[i % ROWS.length].owner }
})

function NavigationSample() {
  const [query] = useSearchParams()
  const [ready, setReady] = useState(false)
  const [picked, setPicked] = useState(HOSTS[HOSTS.length - 1].key)
  const [hostSearch, setHostSearch] = useState('')
  const tabs = msg.admin.integrations.tabs
  const sections = Object.entries(tabs)
  const active = sections.find(([key]) => key === query.get('section'))?.[0] ?? 'security'
  const items = sections.map(([key, label]) => ({
    key,
    label,
    to: `?section=${key}`,
    status:
      ready && key !== 'security' && key !== 'runtime'
        ? { tone: 'success' as const, label: T.tones.success }
        : undefined,
  }))
  return (
    <>
      <Line>
        <Switch aria-label={T.connectionStatus} checked={ready} onChange={setReady} />
        {T.connectionStatus}
      </Line>
      <div className="flex flex-wrap gap-4">
        <div className="w-full min-w-0 md:max-w-72">
          <SectionNav
            label={T.sections.navigation}
            active={active}
            groups={[{ items: items.slice(0, 3) }, { items: items.slice(3) }]}
          />
        </div>
        <SplitPanel
          variant="plain"
          height="auto"
          className="w-full min-w-0 md:h-44 md:grow md:basis-96"
          side={
            <SideList
              label={T.hostList}
              search={{
                value: hostSearch,
                onChange: setHostSearch,
                placeholder: T.hostSearch,
                filter: (item) => item.key.toLowerCase().includes(hostSearch.trim().toLowerCase()),
              }}
              groups={[
                {
                  label: T.hostList,
                  items: HOSTS,
                },
              ]}
              selected={picked}
              onSelect={(key) => {
                setPicked(key)
                setHostSearch('')
              }}
            />
          }
        >
          <div className="p-4">
            <Field label={T.fields.remark} help={T.splitHelp}>
              <Input key={picked} aria-label={T.hostNote} placeholder={picked} />
            </Field>
          </div>
        </SplitPanel>
      </div>
    </>
  )
}

export function Component() {
  usePageCrumbs(CRUMBS)
  const me = useMe()
  const [kind, setKind] = useState<string | number>('once')
  const [products, setProducts] = useState<(string | number)[]>([T.products[0]])
  const [count, setCount] = useState<number | null>(3)
  const [at, setAt] = useState<string | undefined>('2026-12-24 09:30:00')
  const [refreshing, setRefreshing] = useState(false)
  const [older, setOlder] = useState(false)
  const [blocked, setBlocked] = useState(true)
  const [brief, setBrief] = useState(false)
  const [on, setOn] = useState(true)
  const [openedAt] = useState(() => Date.now())
  const [failure, setFailure] = useState<string>()
  if (!import.meta.env.DEV && !me.data?.user.isAdmin)
    return <Panel>{me.isLoading ? <Loading /> : <ForbiddenState />}</Panel>

  const F = T.fields
  const columns: Column<Row>[] = [
    { key: 'host', title: T.table.host, render: (_, r) => <CopyText value={r.id} /> },
    {
      key: 'status',
      title: T.table.status,
      width: 128,
      render: (_, r) => <StatusTag tone={r.tone}>{T.tones[r.tone]}</StatusTag>,
    },
    { key: 'owner', title: T.table.owner, width: 120, render: (_, r) => r.owner },
    { key: 'updated', title: T.table.updated, width: 176, render: () => <Time value={AT} /> },
    {
      key: 'ops',
      title: T.table.actions,
      width: 128,
      render: (_, r) => (
        <RowActions
          actions={[
            r.tone !== 'error' && {
              key: 'log',
              label: T.table.log,
              onClick: () => void toast.info(r.id),
            },
            r.tone !== 'error' && {
              key: 'restart',
              label: T.table.restart,
              onClick: () => void toast.info(r.id),
            },
            {
              key: 'retire',
              label: T.table.retire,
              danger: true,
              disabled: r.tone === 'processing',
              disabledReason: T.disabledReason,
              onClick: () => void toast.info(r.id),
            },
          ]}
        />
      ),
    },
  ]

  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-4">
      <p className="text-muted-foreground">{T.intro}</p>

      <Section title={T.sections.color}>
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-4 lg:grid-cols-6">
          {SWATCH.map(([key, cls]) => (
            <div key={key} className="text-13">
              <div className={`h-12 rounded-md border ${cls}`} />
              <div className="mt-1.5">{T.colors[key]}</div>
              <div className="font-mono text-xs text-muted-foreground">{key}</div>
            </div>
          ))}
        </div>
      </Section>

      <Section title={T.sections.kinds}>
        <KindSamples />
      </Section>

      <Section title={T.sections.categories}>
        <CategorySamples />
      </Section>

      <Section title={T.sections.topics}>
        <TopicSamples />
      </Section>

      <Section title={T.sections.type}>
        <div className="flex flex-col gap-2">
          <p className="num-display text-num-lg">1,286</p>
          <p className="text-xl font-semibold">{T.typeSample}</p>
          <p className="text-base font-medium">{T.typeSample}</p>
          <p className="text-sm">{T.typeSample}</p>
          <p className="text-13 text-muted-foreground">{T.typeSample}</p>
          <p className="font-mono text-code">{T.codeSample}</p>
        </div>
        <Line>
          {[16, 24, 32, 48].map((size) => (
            <Logo key={size} size={size} title={`${T.logoTitle} ${size}`} />
          ))}
        </Line>
      </Section>

      <Section title={T.sections.actions}>
        <Line>
          <Button>
            <Plus aria-hidden />
            {T.buttons.primary}
          </Button>
          <Button variant="outline">
            <Download aria-hidden />
            {T.buttons.outline}
          </Button>
          <Button variant="quiet">{T.buttons.quiet}</Button>
          <Button variant="ghost">{T.buttons.ghost}</Button>
          <Button variant="dashed">
            <Plus aria-hidden />
            {T.buttons.dashed}
          </Button>
          <Button variant="destructive">{T.buttons.danger}</Button>
          <Button variant="destructive-outline">{T.buttons.danger}</Button>
          <Button loading>{T.buttons.loading}</Button>
          <Button size="sm">{T.buttons.primary}</Button>
          <ActionMenu
            items={[
              { key: 'log', label: T.table.log, onClick: () => undefined },
              {
                key: 'restart',
                label: T.table.restart,
                disabled: true,
                disabledReason: T.disabledReason,
                onClick: () => undefined,
              },
              { key: 'retire', label: T.table.retire, danger: true, onClick: () => undefined },
            ]}
          >
            <IconButton label={T.buttons.more} icon={<MoreHorizontal aria-hidden />} />
          </ActionMenu>
        </Line>
        <Line>
          {(
            ['default', 'outline', 'quiet', 'ghost', 'destructive', 'destructive-outline'] as const
          ).map((variant) => (
            <Button key={variant} variant={variant} disabled>
              {T.buttons.disabled}
            </Button>
          ))}
        </Line>
      </Section>

      <Section title={T.sections.toolbar}>
        <ToolbarSample />
      </Section>

      <Section title={T.sections.fields}>
        <div className="grid gap-x-6 sm:grid-cols-2 lg:grid-cols-3">
          <Field label={F.name} required>
            <Input aria-label={F.name} placeholder={F.namePlaceholder} />
          </Field>
          <Field label={F.name} required error={F.error}>
            <Input aria-label={F.name} aria-invalid />
          </Field>
          <Field label={F.name}>
            <Input aria-label={F.name} disabled defaultValue={T.products[0]} />
          </Field>
          <Field label={F.product}>
            <Select
              multiple
              searchable
              aria-label={F.product}
              value={products}
              onChange={setProducts}
              options={T.products.map((p) => ({ value: p, label: p }))}
            />
          </Field>
          <Field label={F.count}>
            <NumberInput
              aria-label={F.count}
              value={count}
              onChange={setCount}
              min={1}
              max={20}
              unit={F.countUnit}
            />
          </Field>
          <Field label={F.start}>
            <DateTimePicker minutes aria-label={F.start} value={at} onChange={setAt} />
          </Field>
          <Field label={F.kind}>
            <Segmented
              aria-label={F.kind}
              value={kind}
              onChange={setKind}
              options={Object.entries(T.kinds).map(([value, label]) => ({ value, label }))}
            />
          </Field>
          <Field label={F.secret}>
            <PasswordInput aria-label={F.secret} autoComplete="off" />
          </Field>
          <Field label={F.enabled}>
            <Line>
              <Switch aria-label={F.enabled} checked={on} onChange={setOn} />
              <Checkbox checked={on} onChange={setOn}>
                {F.notify}
              </Checkbox>
            </Line>
          </Field>
        </div>
        <Field label={F.remark}>
          <Textarea aria-label={F.remark} rows={2} />
        </Field>
      </Section>

      <Section title={T.sections.status}>
        {me.data?.user.name && (
          <Line>
            <NameLink to="/account/profile" icon={<Avatar name={me.data.user.name} size="xs" />}>
              {me.data.user.name}
            </NameLink>
          </Line>
        )}
        <Line>
          {TONES.map(([tone, text]) => (
            <StatusTag key={tone} tone={tone}>
              {text}
            </StatusTag>
          ))}
        </Line>
        <Line>
          {TONES.map(([tone, text]) => (
            <StatusDot key={tone} tone={tone}>
              {text}
            </StatusDot>
          ))}
        </Line>
        <Notice>{T.overlay.body}</Notice>
        <Notice type="warning">{T.disabledReason}</Notice>
        <Notice type="error" title={T.states.error}>
          {T.overlay.confirmBody}
        </Notice>
        <FailureNotice
          items={ROWS.slice(0, 2).map(({ id }) => ({ id, name: id, reason: T.states.error }))}
          onSelect={setFailure}
        />
        {failure && <span role="status">{failure}</span>}
      </Section>

      <Section title={T.sections.navigation}>
        <NavigationSample />
      </Section>

      <Section title={T.sections.data}>
        <DescriptionList
          items={[
            { label: T.table.owner, value: <Person name="initial-admin" /> },
            { label: T.table.updated, value: <Time value={AT} /> },
            { label: T.table.updated, value: <Time value={AT} relative /> },
            {
              label: msg.common.updatedByAndTime,
              value: <ActorTime actor="initial-admin" at={AT} />,
            },
            {
              label: T.table.host,
              value: <CopyText value="b3f1c7e2-9d40-4a55-8d0a-6f0e4d2a9c11" />,
            },
            { label: F.count, value: <Bytes value={734003200} /> },
            { label: msg.delivery.run.cols.duration, value: <Duration seconds={3725} /> },
            { label: msg.status.execution.running, value: <Duration since={openedAt} /> },
            { label: F.remark, value: null },
          ]}
        />
      </Section>

      <Section title={T.sections.objects}>
        <ObjectSamples />
      </Section>

      <Section title={T.sections.file}>
        <DropSample />
      </Section>

      <Panel
        title={T.sections.table}
        extra={
          <Line>
            <Switch
              aria-label={T.table.refreshDemo}
              checked={refreshing}
              onChange={setRefreshing}
            />
            {T.table.refreshDemo}
          </Line>
        }
        height="fit"
        padding="none"
        status={blocked && <PanelReason reason={brief ? T.briefReason : T.panelReason} />}
        footer={
          <>
            <Button variant="outline" disabled={!blocked} onClick={() => setBrief(!brief)}>
              {brief ? T.showFullReason : T.showBriefReason}
            </Button>
            <Button variant="outline" onClick={() => setBlocked(!blocked)}>
              {blocked ? T.hideReason : T.showReason}
            </Button>
          </>
        }
      >
        <DataTable<Row>
          variant="bare"
          flexMinWidth={128}
          cursor={{
            hasPrev: older,
            hasNext: !older,
            onPrev: () => setOlder(false),
            onNext: () => setOlder(true),
          }}
          columns={columns}
          data={older ? OLDER_ROWS : ROWS}
          rowKey={(r) => r.id}
          query={{ ...LOADED, isFetching: refreshing }}
          empty={{ title: T.table.empty }}
        />
      </Panel>

      <Section title={T.sections.inset}>
        <DataTable<Row>
          variant="inset"
          ariaLabel={T.sections.inset}
          noFoot
          columns={columns.slice(0, 3)}
          expansion={rowExpansion<Row>({
            show: msg.common.expandDetail,
            hide: msg.common.collapseDetail,
            name: (r) => r.id,
            render: () => (
              <DescriptionList items={[{ label: T.table.updated, value: <Time value={AT} /> }]} />
            ),
          })}
          data={ROWS.slice(0, 2)}
          rowKey={(r) => r.id}
          query={LOADED}
          empty={{ title: T.table.empty }}
        />
      </Section>

      <Section title={T.sections.overlay}>
        <Overlays />
      </Section>

      <Section title={T.sections.states}>
        <div className="grid gap-4 lg:grid-cols-2">
          <EmptyState
            title={T.states.empty}
            description={T.states.emptyDesc}
            action={
              <>
                <Button variant="outline">{msg.delivery.list.prepare}</Button>
                <CreateButton
                  label={T.buttons.primary}
                  onClick={() => toast.info(T.buttons.primary)}
                />
              </>
            }
          />
          <NoMatchState title={T.states.noMatch} onClear={() => undefined} />
          <ErrorState error={new Error(T.states.error)} onRetry={() => undefined} />
          <ForbiddenState />
          <ErrorState
            error={
              new ApiError(500, '', 'INTERNAL_ERROR', { requestId: 'req_146c2f8abcd0123456789abc' })
            }
          />
          <Loading rows={3} />
        </div>
        <p className="text-13 text-muted-foreground">{T.states.pageGuard}</p>
        <PageState kind="forbidden" />
      </Section>

      <Section title={T.sections.charts}>
        <TimeSeries
          ariaLabel={T.charts.cpu}
          height={220}
          x={HOURS}
          unit="%"
          series={[1, 2, 3].map((n) => ({
            name: T.charts.line.replace('{n}', String(n)),
            data: wave(n),
          }))}
        />
        <TimeSeries
          ariaLabel={T.charts.calls}
          height={256}
          x={HOURS}
          series={[
            { name: T.charts.calls, data: wave(4).map((n) => n * 21) },
            {
              name: T.charts.errors,
              color: 'destructive',
              lower: true,
              data: HOURS.map(() => 0),
            },
          ]}
        />
        <MiniBars
          label={T.charts.days}
          legend={[T.tones.error, T.charts.others]}
          values={wave(2)
            .slice(0, 14)
            .map((total, i) => ({ total, failed: i % 5 === 3 ? 6 : i % 4 === 0 ? 2 : 0 }))}
        />
        <HexGrid
          ariaLabel={T.charts.hosts}
          mode="node"
          size={26}
          groups={HEX}
          labels={{
            ok: T.colors.success,
            warn: T.colors.warning,
            err: T.colors.destructive,
            idle: T.tones.neutral,
            unknown: T.tones.neutral,
          }}
        />
      </Section>
    </div>
  )
}
