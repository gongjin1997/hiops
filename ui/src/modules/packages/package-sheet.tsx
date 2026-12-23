import type { ReactNode } from 'react'
import { DescriptionList } from '@/components/common/description-list'
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { size } from '@/lib/time'
import type { HostRole, Package, Param, Step } from '@/types/api'

const count = (h: HostRole) =>
  h.min === h.max ? `${h.min} 台` : h.max ? `${h.min} 到 ${h.max} 台` : `至少 ${h.min} 台`

const where = (x: Step, p: Package) =>
  [
    x.on?.length
      ? x.on.map((r) => p.spec.hosts.find((h) => h.role === r)?.title ?? r).join('、')
      : '',
    x.first ? '只在第一台' : '',
    x.serial ? '一台一台做' : '',
  ]
    .filter(Boolean)
    .join('，')

const defaultOf = (x: Param) =>
  x.from
    ? `取自 ${x.from}`
    : x.type === 'password' && x.default !== null
      ? '有，不显示'
      : x.generate
        ? '自动生成'
        : (x.default ?? (x.optional ? '可以不填' : '必须填'))

/** 一个安装包里写了什么 */
export function PackageSheet({ pkg, onClose }: { pkg: Package | null; onClose: () => void }) {
  return (
    <Sheet open={!!pkg} onOpenChange={(open) => !open && onClose()}>
      <SheetContent className="sm:max-w-2xl">
        {pkg && (
          <>
            <SheetHeader>
              <SheetTitle>
                {pkg.spec.title} {pkg.version}
              </SheetTitle>
              <SheetDescription>{pkg.spec.description || '这个安装包没有写说明'}</SheetDescription>
            </SheetHeader>
            <SheetBody className="space-y-6">
              <Detail p={pkg} />
            </SheetBody>
          </>
        )}
      </SheetContent>
    </Sheet>
  )
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <h3 className="mb-2 text-15 font-semibold">{title}</h3>
      <div className="overflow-hidden rounded-lg border">{children}</div>
    </section>
  )
}

function Detail({ p }: { p: Package }) {
  const spec = p.spec
  const need = spec.requires
  const steps: [string, Step[] | null][] = [
    ['安装', spec.install],
    ['升级', spec.upgrade],
    ['检查', spec.check],
    ['卸载', spec.uninstall],
  ]
  const wants = [
    need.arch?.length ? need.arch.join('、') : '',
    need.cpu ? `CPU ${need.cpu} 核` : '',
    need.memory ? `内存 ${size(need.memory)}` : '',
    need.disk ? `磁盘 ${size(need.disk)}` : '',
  ].filter(Boolean)
  return (
    <>
      <DescriptionList
        cols={1}
        layout="horizontal"
        items={[
          { label: '包名', value: <span className="font-mono text-code">{p.name}</span> },
          { label: '机器', value: spec.hosts.map((h) => `${h.title} ${count(h)}`).join('；') },
          { label: '要求', value: wants.join('，'), hidden: !wants.length },
        ]}
      />
      {!!spec.params?.length && (
        <Part title="安装时要填的">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>名称</TableHead>
                <TableHead>变量</TableHead>
                <TableHead>默认</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {spec.params.map((x) => (
                <TableRow key={x.name}>
                  <TableCell>{x.title}</TableCell>
                  <TableCell className="font-mono text-code">{x.name}</TableCell>
                  <TableCell className="max-w-52 truncate" title={defaultOf(x)}>
                    {defaultOf(x)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </Part>
      )}
      {steps.map(
        ([title, list]) =>
          !!list?.length && (
            <Part key={title} title={title}>
              <Table>
                <TableBody>
                  {list.map((x, i) => {
                    const does = x.run || x.http || x.tcp
                    return (
                      <TableRow key={i}>
                        <TableCell className="w-44">{x.name}</TableCell>
                        <TableCell className="max-w-64 truncate font-mono text-code" title={does}>
                          {does.split('\n')[0]}
                        </TableCell>
                        <TableCell className="text-right text-13 text-muted-foreground">
                          {where(x, p)}
                        </TableCell>
                      </TableRow>
                    )
                  })}
                </TableBody>
              </Table>
            </Part>
          ),
      )}
      <Part title={`文件（${p.files.length} 个）`}>
        <div className="max-h-80 overflow-auto">
          <Table>
            <TableBody>
              {p.files.map((f) => (
                <TableRow key={f.path}>
                  <TableCell className="max-w-96 truncate font-mono text-code" title={f.path}>
                    {f.path}
                  </TableCell>
                  <TableCell className="text-right text-13 tabular-nums text-muted-foreground">
                    {size(f.size)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      </Part>
    </>
  )
}
