import { Link, useNavigate } from '@tanstack/react-router'
import { Ellipsis } from 'lucide-react'
import { useState } from 'react'
import { z } from 'zod'
import { confirm } from '@/components/common/confirm'
import { FormDialog } from '@/components/common/form-dialog'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Field } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { usePermission } from '@/hooks/use-permission'
import { useRefresh } from '@/hooks/use-refresh'
import { runApi } from '@/modules/runs/api'
import type { InstallDetail } from '@/types/api'
import { installApi } from './api'
import { useDo } from './use-do'

/** 能对这套安装做什么 */
export function Actions({ d }: { d: InstallDetail }) {
  const start = useDo()
  const navigate = useNavigate()
  const [dialog, setDialog] = useState<'' | 'rename' | 'uninstall'>('')
  const [busy, setBusy] = useState(false)
  if (!usePermission('operate')) return null
  if (d.removedAt)
    return (
      d.versions.length > 0 && (
        <Button variant="outline" asChild>
          <Link to="/installs/new" search={{ package: d.package, like: d.id }}>
            再装一次
          </Link>
        </Button>
      )
    )
  const now = (f: () => Promise<unknown>) => {
    setBusy(true)
    void start(f).finally(() => setBusy(false))
  }
  if (d.status === 'running')
    return (
      <Button
        variant="outline"
        className="text-destructive"
        loading={busy}
        onClick={() => now(() => runApi.stop(d.run.id))}
      >
        {d.run.status === 'stopping' ? '不等了，马上停' : '停止'}
      </Button>
    )

  const forget = () =>
    void confirm({
      title: '只删记录？',
      description: `机器上的东西不动，照样运行，只是平台上不再管“${d.name}”。机器已经没了，或者改用别的办法管它时用。`,
      confirmText: '删除记录',
      danger: true,
      onConfirm: async () => {
        if (await start(() => installApi.forget(d.id))) await navigate({ to: '/installs' })
      },
    })
  const uninstall = async () => {
    const { all, offline } = machines(d)
    if (!all.length || offline.length < all.length) return setDialog('uninstall')
    const drop = await confirm({
      title: '现在卸载不了',
      description: `${offline.map((h) => h.name).join('、')} 都离线，没法在上面执行卸载。等它们上线再卸载；机器已经没了的话，删掉平台上的记录就行。`,
      confirmText: '只删记录',
      danger: true,
    })
    if (drop) forget()
  }
  return (
    <>
      {d.canCheck && d.status === 'ok' && (
        <Button variant="outline" loading={busy} onClick={() => now(() => installApi.check(d.id))}>
          检查
        </Button>
      )}
      <Button variant="outline" asChild>
        <Link to="/installs/$id/change" params={{ id: d.id }}>
          改设置
        </Link>
      </Button>
      {d.latest && d.status !== 'failed' && (
        <Button asChild>
          <Link to="/installs/$id/change" params={{ id: d.id }} search={{ version: d.latest }}>
            升级到 {d.latest}
          </Link>
        </Button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="outline" size="icon" aria-label="更多操作">
            <Ellipsis />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem onSelect={() => setDialog('rename')}>改名称</DropdownMenuItem>
          <DropdownMenuSeparator />
          <DropdownMenuItem destructive onSelect={() => void uninstall()}>
            卸载
          </DropdownMenuItem>
          <DropdownMenuItem destructive onSelect={forget}>
            只删记录
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      {dialog === 'rename' && <Rename d={d} onClose={() => setDialog('')} />}
      {dialog === 'uninstall' && <Uninstall d={d} onClose={() => setDialog('')} />}
    </>
  )
}

export const nameSchema = z.string().trim().min(1, '起个名字').max(50, '最多 50 个字')

function Rename({ d, onClose }: { d: InstallDetail; onClose: () => void }) {
  const refresh = useRefresh()
  return (
    <FormDialog
      title="改名称"
      schema={z.object({ name: nameSchema })}
      initial={{ name: d.name }}
      onClose={onClose}
      onSubmit={async ({ name }) => {
        await installApi.rename(d.id, name)
        await refresh('install', 'installs')
      }}
    >
      <Field name="name" label="名称">
        {(f) => <Input {...f} autoFocus />}
      </Field>
    </FormDialog>
  )
}

function machines(d: InstallDetail) {
  const all = d.roles
    .flatMap((r) => r.hosts)
    .filter((h, i, hosts) => hosts.findIndex((x) => x.id === h.id) === i)
  return { all, online: all.filter((h) => h.online), offline: all.filter((h) => !h.online) }
}

/** 卸载前把后果说清楚：在哪些机器上做、谁还在用、哪些机器离线 */
function Uninstall({ d, onClose }: { d: InstallDetail; onClose: () => void }) {
  const refresh = useRefresh()
  const { online, offline } = machines(d)
  const schema = z.object({
    name: z.string().refine((v) => v.trim() === d.name, '和名称不一样'),
  })
  return (
    <FormDialog
      title={`卸载 ${d.name}`}
      submitText="卸载"
      danger
      schema={schema}
      initial={{ name: '' }}
      onClose={onClose}
      onSubmit={async () => {
        await installApi.uninstall(d.id, offline.length > 0)
        await refresh('install', 'installs')
      }}
    >
      <p className="text-sm leading-6">
        会在 {online.map((h) => h.name).join('、')} 上
        {d.canUninstall ? '执行安装包里的卸载步骤，再清掉平台下发的文件' : '清掉平台下发的文件'}
        。数据删不删，看安装包怎么写的，先备份。
      </p>
      {!d.canUninstall && (
        <Alert tone="warning">
          这个安装包没写卸载步骤，已经装好的服务会继续运行，要自己到机器上停。
        </Alert>
      )}
      {d.usedBy.length > 0 && (
        <Alert tone="warning">
          {d.usedBy.map((x) => x.name).join('、')} 还在用它，卸载后会受影响。
        </Alert>
      )}
      {offline.length > 0 && (
        <Alert tone="warning">
          {offline.map((h) => h.name).join('、')} 离线，这次不管它，上面的东西会留着。
        </Alert>
      )}
      <Field name="name" label={`输入“${d.name}”确认`}>
        {(f) => <Input {...f} autoFocus autoComplete="off" />}
      </Field>
    </FormDialog>
  )
}
