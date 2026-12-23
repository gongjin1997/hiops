import type { FieldErrors, Resolver } from 'react-hook-form'
import { size } from '@/lib/time'
import { freeDisk } from '@/modules/hosts/api'
import type { Host, HostRole, InstallDetail, InstallRow, Package, Param, Spec } from '@/types/api'

/** 表单里的一项设置：开关是布尔，数字是数，其他是文字 */
export type ParamValue = string | number | boolean | null | undefined
export interface Values {
  name: string
  version: string
  hosts: Record<string, string[]>
  params: Record<string, ParamValue>
  /** 取自别的安装时，包名 → 用哪一套；空的是手工填 */
  sources: Record<string, string>
}

export const asText = (v: ParamValue): string =>
  v === undefined || v === null ? '' : String(v).trim()
export const sourceOf = (p: Param) => p.from.split('.')[0]!
/** 没有默认值、不会自动生成、又不能空着的，必须由人填 */
export const mustFill = (p: Param) =>
  p.default === null && !p.optional && !p.generate && p.type !== 'bool'
/** 设置里要取自别的安装的，按包名归在一起 */
export const sourcePackages = (spec: Spec) => [
  ...new Set((spec.params ?? []).filter((p) => p.from).map(sourceOf)),
]
/** 能给它用的安装：同一个环境里、这个包、装成过 */
export const candidates = (installs: InstallRow[], pkg: string, self?: string) =>
  installs.filter((i) => i.package === pkg && i.version && i.id !== self)

export const countText = (r: HostRole) =>
  r.min === r.max
    ? `选 ${r.min} 台`
    : r.max
      ? `选 ${r.min} 到 ${r.max} 台`
      : r.min
        ? `至少 ${r.min} 台`
        : '可以不选'

export const fitsArch = (spec: Spec, h: Host) =>
  !spec.requires.arch?.length || spec.requires.arch.includes(h.facts.arch)

/** 密码填过就不再显示出来，空着表示接着用原来的 */
export const isKept = (p: Param, like?: InstallDetail) =>
  p.type === 'password' && like?.params[p.name] !== undefined

function startValue(p: Param, like?: InstallDetail): ParamValue {
  if (isKept(p, like)) return ''
  const v = like?.params[p.name] ?? p.default ?? ''
  if (p.type === 'bool') return v === 'true'
  if (p.type === 'number' || p.type === 'port') return v === '' ? null : Number(v)
  return v
}
/** 一个版本的各项设置一开始填什么：照着的那套有就用它的，没有就用默认值 */
export const startParams = (spec: Spec, like?: InstallDetail) =>
  Object.fromEntries((spec.params ?? []).map((p) => [p.name, startValue(p, like)]))

export const startSources = (
  spec: Spec,
  installs: InstallRow[],
  like?: InstallDetail,
  self?: string,
) =>
  Object.fromEntries(
    sourcePackages(spec).map((pkg) => {
      const list = candidates(installs, pkg, self)
      const before = like ? like.sources.find((x) => x.package === pkg)?.id : list[0]?.id
      return [pkg, list.some((i) => i.id === before) ? before! : '']
    }),
  )

export function startValues(
  versions: Package[],
  hosts: Host[],
  installs: InstallRow[],
  { wanted, like, self }: { wanted?: string; like?: InstallDetail; self?: string },
): Values {
  // 上次没做完的，接着上次要装的版本改
  const before = like && (like.status === 'failed' || !like.version ? like.target : like.version)
  const start = versions.find((p) => p.version === (wanted ?? before)) ?? versions[0]!
  const { spec } = start
  const fit = hosts.filter((h) => h.online && fitsArch(spec, h))
  const roles = Object.fromEntries(
    spec.hosts.map((r) => [r.role, r.min > 0 && fit.length === 1 && !like ? [fit[0]!.id] : []]),
  )
  for (const r of like?.roles ?? [])
    roles[r.role] = r.hosts.filter((h) => !h.deleted).map((h) => h.id)
  return {
    name: [like?.name, spec.title].find((x) => x && !installs.some((i) => i.name === x)) ?? '',
    version: start.version,
    hosts: roles,
    params: startParams(spec, like),
    sources: startSources(spec, installs, like, self),
  }
}

/** 真正要填、要交的设置：取自别的安装的不算 */
export const ownParams = (spec: Spec, sources: Record<string, string>) =>
  (spec.params ?? []).filter((p) => !p.from || !sources[sourceOf(p)])

/** 交之前先查一遍，查出来的标在那一项上。更细的规则由平台判断 */
export const checkValues =
  (versions: Package[], editing: boolean, like?: InstallDetail): Resolver<Values> =>
  (v) => {
    const spec = versions.find((p) => p.version === v.version)!.spec
    const error = (message: string) => ({ type: 'custom', message })
    const hosts: Record<string, unknown> = {}
    const params: Record<string, unknown> = {}
    for (const r of spec.hosts) {
      const n = v.hosts[r.role]?.length ?? 0
      if (n < r.min || (r.max && n > r.max)) hosts[r.role] = error(countText(r))
    }
    for (const p of ownParams(spec, v.sources))
      if (mustFill(p) && !isKept(p, like) && !asText(v.params[p.name]))
        params[p.name] = error(`请填“${p.title}”`)
    const name = editing
      ? undefined
      : !v.name.trim()
        ? error('起个名字')
        : v.name.trim().length > 50
          ? error('最多 50 个字')
          : undefined
    const errors = {
      ...(name && { name }),
      ...(Object.keys(hosts).length && { hosts }),
      ...(Object.keys(params).length && { params }),
    } as FieldErrors<Values>
    return Object.keys(errors).length ? { values: {}, errors } : { values: v, errors: {} }
  }

/** 交给平台的内容 */
export const toBody = (spec: Spec, v: Values) => ({
  version: v.version,
  hosts: Object.fromEntries(spec.hosts.map((r) => [r.role, v.hosts[r.role] ?? []])),
  params: Object.fromEntries(
    ownParams(spec, v.sources).map((p) => [p.name, asText(v.params[p.name])]),
  ),
  sources: Object.fromEntries(sourcePackages(spec).map((pkg) => [pkg, v.sources[pkg] ?? ''])),
})

/** 机器够不够装，不够只提醒，不拦着：测试环境常常就是小 */
export function shortage(spec: Spec, h: Host): string {
  const { cpu, memory, disk } = spec.requires
  const f = h.facts
  const out: string[] = []
  if (cpu && f.cpu < cpu) out.push(`CPU ${f.cpu} 核，要 ${cpu} 核`)
  // 系统报的总要比标称的少一些
  if (memory && f.memory < memory * 0.9) out.push(`内存 ${size(f.memory)}，要 ${size(memory)}`)
  const free = freeDisk(f)
  if (disk && free !== undefined && free < disk)
    out.push(`磁盘最多的分区剩 ${size(free)}，要 ${size(disk)}`)
  return out.length ? `${h.name}：${out.join('；')}` : ''
}

/** 机器上现在多半是哪个版本，没装成过为空 */
export const versionNow = (d?: InstallDetail) =>
  !d?.version ? '' : d.status === 'failed' ? d.target : d.version

/** 这次执行的是不是专门的升级步骤，和平台同一个判断。是的话不能同时换机器：新加的机器上没有旧版本可升 */
export function runsUpgrade(spec: Spec, version: string, d?: InstallDetail): boolean {
  const now = versionNow(d)
  if (!d || !now || !spec.upgrade?.length) return false
  return version !== now || (d.status === 'failed' && ['upgrade', 'rollback'].includes(d.action))
}

/** 和现在比，改了什么 */
export function changesOf(spec: Spec, d: InstallDetail, v: Values, nameOf: (id: string) => string) {
  const out: string[] = []
  const now = versionNow(d) || d.target
  if (v.version !== now) out.push(`版本 ${now} → ${v.version}`)
  for (const r of spec.hosts) {
    const before = d.roles.find((x) => x.role === r.role)?.hosts.map((h) => h.id) ?? []
    const after = v.hosts[r.role] ?? []
    const add = after.filter((id) => !before.includes(id))
    const drop = before.filter((id) => !after.includes(id))
    if (add.length) out.push(`${r.title}加上 ${add.map(nameOf).join('、')}`)
    if (drop.length) out.push(`${r.title}去掉 ${drop.map(nameOf).join('、')}，会在上面执行卸载`)
  }
  for (const p of ownParams(spec, v.sources)) {
    const after = asText(v.params[p.name])
    const before = d.params[p.name] ?? p.default ?? (p.type === 'bool' ? 'false' : '')
    if (p.type === 'password') {
      if (after) out.push(`换${p.title}`)
    } else if (after !== before) out.push(`${p.title} ${before || '（空）'} → ${after || '（空）'}`)
  }
  for (const x of d.sources)
    if (x.changed.length) out.push(`${x.changed.join('、')}换成 ${x.name} 现在的`)
  return out
}
