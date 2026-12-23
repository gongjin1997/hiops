import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate, useRouter } from '@tanstack/react-router'
import { ChevronRight } from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { DescriptionList } from '@/components/common/description-list'
import { markField } from '@/components/common/form-dialog'
import { linkClass } from '@/components/common/value'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Field, Form, FormGrid } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { useRefresh } from '@/hooks/use-refresh'
import { errorMessage } from '@/lib/http'
import { cn } from '@/lib/utils'
import { useEnv } from '@/stores/env'
import type { Host, InstallDetail, InstallRow, Package, Param, Spec } from '@/types/api'
import { packagesQuery } from '@/modules/packages/api'
import { installApi } from './api'
import { HostField, ParamField, SourceField } from './fields'
import {
  candidates,
  changesOf,
  checkValues,
  mustFill,
  runsUpgrade,
  shortage,
  sourceOf,
  sourcePackages,
  startParams,
  startSources,
  startValues,
  toBody,
  versionNow,
  type Values,
} from './form-model'

/**
 * 填一页，右边随时能看到会做什么。
 * detail 是要改的那套，新装时没有；like 是填的时候照着的那套：改的时候是它自己，再装一次时是以前那套。
 */
export function Editor({
  versions,
  wanted,
  detail,
  like,
  hosts,
  installs,
}: {
  versions: Package[]
  wanted?: string
  detail?: InstallDetail
  like?: InstallDetail
  hosts: Host[]
  installs: InstallRow[]
}) {
  const env = useEnv()
  const navigate = useNavigate()
  const router = useRouter()
  const refresh = useRefresh()
  const titles = useQuery(packagesQuery()).data
  const [error, setError] = useState('')
  const [base] = useState(detail?.last ?? '') // 照着哪次改动填的，中途别人改过的话平台会拦下来
  // 只在打开时算一次；后面别处的变化不能冲掉正在填的
  const [initial] = useState(() =>
    startValues(versions, hosts, installs, { wanted, like, self: detail?.id }),
  )
  const form = useForm<Values>({
    defaultValues: initial,
    resolver: checkValues(versions, !!detail, like),
  })
  const values = useWatch({ control: form.control }) as Values
  const { version, sources } = values
  const spec = (versions.find((p) => p.version === version) ?? versions[0]!).spec
  const own = (spec.params ?? []).filter((p) => !p.from)
  const later = own.filter((p) => !mustFill(p))
  const [more, setMore] = useState(() => !!like || own.length <= 4) // 项数少就直接展开

  // 换版本：新版本多出来的设置补上默认值；新装时全部换成新版本的
  const pick = (v: string) => {
    const next = versions.find((p) => p.version === v)!.spec
    form.setValue('version', v)
    const keep = <T,>(fresh: Record<string, T>, old: Record<string, T>) =>
      detail
        ? Object.fromEntries(Object.entries(fresh).map(([k, x]) => [k, k in old ? old[k]! : x]))
        : fresh
    form.setValue('params', keep(startParams(next, like), form.getValues('params')))
    form.setValue(
      'sources',
      keep(startSources(next, installs, like, detail?.id), form.getValues('sources')),
    )
    form.clearErrors()
  }

  const now = versionNow(detail)
  const at = (v: string) => versions.findIndex((p) => p.version === v)
  const down = !!now && version !== now && at(now) >= 0 && at(version) > at(now)
  const verb = !now
    ? '安装'
    : version === now
      ? '保存并执行'
      : `${down ? '回退' : '升级'}到 ${version}`
  const locked = runsUpgrade(spec, version, detail)
  useEffect(() => {
    if (locked) form.setValue('hosts', { ...form.getValues('hosts'), ...initial.hosts })
  }, [locked, form, initial])

  const save = async (v: Values) => {
    setError('')
    const body = toBody(spec, v)
    try {
      const id = detail
        ? detail.id
        : (
            await installApi.create({
              ...body,
              env,
              name: v.name.trim(),
              package: spec.name,
              ...(like && { like: like.id }),
            })
          ).id
      if (detail) await installApi.change(id, { ...body, base })
      await refresh('installs', 'install')
      await navigate({ to: '/installs/$id', params: { id } })
    } catch (e) {
      setMore(true) // 出错的那一项可能收在“更多设置”里
      if (!markField(form, e)) setError(errorMessage(e))
    }
  }
  const field = (p: Param) => (
    <ParamField key={`${version} ${p.name}`} param={p} like={like} editing={!!detail} />
  )
  const from = sourcePackages(spec)
  return (
    <Form
      form={form}
      onSubmit={save}
      onInvalid={(errors) => {
        if (later.some((p) => errors.params?.[p.name])) setMore(true)
      }}
      className="grid min-h-0 gap-5 space-y-0 lg:grid-cols-[minmax(0,1fr)_340px] 2xl:grid-cols-[minmax(0,1fr)_400px]"
    >
      <Card className="min-h-0 space-y-5 overflow-y-auto p-6">
        <FormGrid>
          {!detail && (
            <Field<Values, 'name'> name="name" label="名称" description="在平台上怎么叫它">
              {(f) => <Input {...f} />}
            </Field>
          )}
          <Field<Values, 'version'> name="version" label="版本">
            {(f) => (
              <Select
                {...f}
                onChange={(v) => v && pick(v)}
                options={versions.map((p) => ({
                  value: p.version,
                  label: p.version + versionNote(p.version, detail),
                }))}
              />
            )}
          </Field>
        </FormGrid>
        {down && (
          <Alert tone="warning">
            回退只换程序，升级时改过的数据不会还原。先看看这个软件能不能退，数据要先备份。
          </Alert>
        )}
        {spec.hosts.length > 1 && <Heading>装到哪些机器</Heading>}
        {!hosts.length && (
          <Alert tone="warning">
            这个环境还没有机器，先
            <Link className={linkClass} to="/hosts" search={{ join: true }}>
              接入机器
            </Link>
            。
          </Alert>
        )}
        {spec.hosts.map((r) => (
          <HostField
            key={r.role}
            role={r}
            spec={spec}
            hosts={hosts}
            locked={locked && !!initial.hosts[r.role]}
          />
        ))}
        <Warnings spec={spec} values={values} hosts={hosts} installs={installs} self={detail?.id} />
        {(from.length > 0 || own.some(mustFill)) && <Heading>设置</Heading>}
        {from.map((pkg) => {
          const list = candidates(installs, pkg, detail?.id)
          return (
            <SourceField
              key={pkg}
              pkg={pkg}
              title={titles?.find((p) => p.name === pkg)?.spec.title ?? list[0]?.title ?? pkg}
              params={(spec.params ?? []).filter((p) => p.from && sourceOf(p) === pkg)}
              installs={list}
              chosen={sources[pkg] ?? ''}
              field={field}
            />
          )
        })}
        {own.some(mustFill) && <FormGrid>{own.filter(mustFill).map(field)}</FormGrid>}
        {later.length > 0 && (
          <Collapsible open={more} onOpenChange={setMore}>
            <CollapsibleTrigger className="group flex items-center gap-1.5 rounded text-sm font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40">
              <ChevronRight className="size-4 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" />
              更多设置（{later.length} 项，不改也能装）
            </CollapsibleTrigger>
            <CollapsibleContent className={cn(more && 'overflow-visible')}>
              <FormGrid className="pt-4">{later.map(field)}</FormGrid>
            </CollapsibleContent>
          </Collapsible>
        )}
      </Card>
      <Card className="flex min-h-0 flex-col">
        <h2 className="px-5 pb-3 pt-4 text-base font-semibold leading-6">
          {detail ? '会改什么' : '会装什么'}
        </h2>
        <div className="min-h-0 flex-1 overflow-y-auto px-5 pb-5">
          <Summary
            spec={spec}
            detail={detail}
            values={values}
            hosts={hosts}
            installs={installs}
            upgrade={locked}
          />
          {error && (
            <Alert tone="danger" className="mt-4">
              {error}
            </Alert>
          )}
        </div>
        <div className="flex gap-2 border-t p-4">
          <Button type="submit" className="flex-1" loading={form.formState.isSubmitting}>
            {verb}
          </Button>
          <Button variant="outline" onClick={() => router.history.back()}>
            取消
          </Button>
        </div>
      </Card>
    </Form>
  )
}

const Heading = ({ children }: { children: ReactNode }) => (
  <h2 className="pt-1 text-15 font-semibold">{children}</h2>
)

function versionNote(v: string, d?: InstallDetail) {
  if (!d?.version) return ''
  const failed = d.status === 'failed'
  if (failed && v === d.target && v !== d.version) return '（上次没装完的）'
  if (v !== d.version) return ''
  return failed && v !== d.target ? '（原来的）' : '（现在的）'
}

/** 选好机器以后要提醒的：离线、太小、已经装着同一个软件。都不拦着 */
function Warnings({
  spec,
  values,
  hosts,
  installs,
  self,
}: {
  spec: Spec
  values: Values
  hosts: Host[]
  installs: InstallRow[]
  self?: string
}) {
  const used = [...new Set(Object.values(values.hosts).flat())]
    .map((id) => hosts.find((h) => h.id === id))
    .filter((h) => h !== undefined)
  const offline = used.filter((h) => !h.online)
  const short = used.map((h) => shortage(spec, h)).filter(Boolean)
  const twice = installs
    .filter((i) => i.package === spec.name && i.id !== self)
    .map((i) => ({ name: i.name, same: used.filter((h) => i.hosts.includes(h.name)) }))
    .filter((x) => x.same.length)
  return (
    <>
      {offline.length > 0 && (
        <Alert tone="warning">
          {offline.map((h) => h.name).join('、')} 离线，现在装不了。先让它恢复连接，或者换一台。
        </Alert>
      )}
      {short.length > 0 && (
        <Alert tone="warning" title="机器比要求的小，可能装不上或跑不动">
          {short.map((x) => (
            <div key={x}>{x}</div>
          ))}
        </Alert>
      )}
      {twice.length > 0 && (
        <Alert tone="warning">
          {twice
            .map((x) => `${x.same.map((h) => h.name).join('、')} 上已经装着“${x.name}”`)
            .join('；')}
          ，是同一个软件，端口和目录可能会撞。
        </Alert>
      )}
    </>
  )
}

function Summary({
  spec,
  detail,
  values,
  hosts,
  installs,
  upgrade,
}: {
  spec: Spec
  detail?: InstallDetail
  values: Values
  hosts: Host[]
  installs: InstallRow[]
  upgrade: boolean
}) {
  const nameOf = (id: string) => hosts.find((h) => h.id === id)?.name ?? id
  const sources = Object.values(values.sources)
    .map((id) => installs.find((i) => i.id === id)?.name)
    .filter(Boolean)
  const removes = !!detail?.roles.some((r) =>
    r.hosts.some((h) => !(values.hosts[r.role] ?? []).includes(h.id)),
  )
  const changes = detail ? changesOf(spec, detail, values, nameOf) : []
  const steps = [
    '检查机器，下发文件',
    ...((upgrade ? spec.upgrade : spec.install) ?? []).map((x) => x.name),
    ...(spec.check ?? []).map((x) => x.name),
    ...(removes ? ['在去掉的机器上执行卸载'] : []),
  ]
  return (
    <DescriptionList
      cols={1}
      items={[
        { label: '软件', value: `${spec.title} ${values.version}` },
        ...spec.hosts.map((r) => ({
          label: r.title,
          value: values.hosts[r.role]?.length ? (
            values.hosts[r.role]!.map(nameOf).join('、')
          ) : (
            <span className="text-muted-foreground">还没选</span>
          ),
        })),
        { label: '用到', value: sources.join('、'), hidden: !sources.length },
        {
          label: '改动',
          hidden: !detail,
          value: changes.length ? (
            <ul className="space-y-1">
              {changes.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
          ) : detail?.status === 'failed' ? (
            '没有改动，按上次填的从头再做'
          ) : (
            '没有改动，按原来的设置再执行一遍'
          ),
        },
        {
          label: '依次执行',
          value: (
            <ol className="list-decimal space-y-1 pl-4 marker:text-muted-foreground">
              {steps.map((x, i) => (
                <li key={i}>{x}</li>
              ))}
            </ol>
          ),
        },
      ]}
    />
  )
}
