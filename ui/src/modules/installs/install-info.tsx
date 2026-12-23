import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import type { ReactNode } from 'react'
import { DescriptionList, type DescriptionItem } from '@/components/common/description-list'
import { linkClass, Secret, Value } from '@/components/common/value'
import { Panel } from '@/components/ui/card'
import { useTime } from '@/lib/time'
import { packagesQuery } from '@/modules/packages/api'
import { actionText } from '@/modules/runs/names'
import type { InstallDetail, Param } from '@/types/api'
import { installApi } from './api'

const useSpec = (d: InstallDetail) =>
  useQuery(packagesQuery()).data?.find(
    (p) => p.name === d.package && p.version === (d.version || d.target),
  )?.spec

/** 几个安装的名字，点了过去 */
export const InstallLinks = ({ items }: { items: { id: string; name: string }[] }) => (
  <>
    {items.map((x, i) => (
      <span key={x.id}>
        {i > 0 && '、'}
        <Link className={linkClass} to="/installs/$id" params={{ id: x.id }}>
          {x.name}
        </Link>
      </span>
    ))}
  </>
)

/** 装好以后怎么用：地址、账号、密码 */
export function Access({ d }: { d: InstallDetail }) {
  return (
    <Panel title="访问信息" className="shrink-0">
      {d.status === 'failed' && d.outputs.length > 0 && (
        <p className="mb-3 text-13 text-muted-foreground">
          上次{actionText[d.run.action]}没做完，这是那以前的。
        </p>
      )}
      {d.outputs.length ? (
        <DescriptionList
          cols={1}
          layout="horizontal"
          items={d.outputs.map((o) => ({
            label: o.title,
            value: o.secret ? (
              <Secret get={() => installApi.secret(d.id, o.name)} />
            ) : (
              <Value text={o.value} />
            ),
          }))}
        />
      ) : (
        <p className="text-sm text-muted-foreground">
          {d.version ? '这个安装包没有写访问信息。' : '装好以后，地址和账号显示在这里。'}
        </p>
      )}
    </Panel>
  )
}

/** 选的、填的，照人看得懂的样子显示 */
function shown(p: Param, v: string): ReactNode {
  if (p.type === 'bool') return v === 'true' ? '是' : '否'
  return p.options?.find((o) => o.value === v)?.title ?? v
}

/** 装的是什么、装在哪些机器上、用到谁、设置是什么 */
export function Contents({ d }: { d: InstallDetail }) {
  const time = useTime()
  const own = (useSpec(d)?.params ?? []).filter((p) => !p.from)
  const items: DescriptionItem[] = [
    { label: '软件', value: `${d.title} ${d.version || d.target}` },
    ...d.roles.map((r) => ({
      label: r.title,
      value: r.hosts.length
        ? r.hosts.map((h) => (
            <div key={h.id}>
              {h.name}{' '}
              <span className="text-13 text-muted-foreground">
                {h.ip}
                {h.deleted ? ' · 已删除' : h.online ? '' : ' · 离线'}
              </span>
            </div>
          ))
        : '没有选',
    })),
    ...(d.sources.length ? [{ label: '用到', value: <InstallLinks items={d.sources} /> }] : []),
    ...(d.usedBy.length ? [{ label: '谁在用它', value: <InstallLinks items={d.usedBy} /> }] : []),
    ...own
      .filter((p) => p.type !== 'password' && d.params[p.name])
      .map((p) => ({ label: p.title, value: shown(p, d.params[p.name]!) })),
    ...(d.outputs.some((o) => o.secret)
      ? []
      : own
          .filter((p) => p.type === 'password' && p.name in d.params)
          .map((p) => ({
            label: p.title,
            value: <Secret get={() => installApi.secret(d.id, p.name)} />,
          }))),
    { label: '安装', value: `${d.createdBy}，${time(d.createdAt)}` },
  ]
  return (
    <Panel title="装了什么" className="shrink-0">
      <DescriptionList cols={1} layout="horizontal" items={items} />
    </Panel>
  )
}
