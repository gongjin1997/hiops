import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Check } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { Can } from '@/components/common/misc'
import { Page } from '@/components/common/page'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { useRefresh } from '@/hooks/use-refresh'
import { act } from '@/lib/act'
import { cn } from '@/lib/utils'
import { hostsQuery } from '@/modules/hosts/api'
import { packageApi, packagesQuery } from '@/modules/packages/api'
import { useEnv } from '@/stores/env'

/** 环境里还什么都没装：告诉人先做什么、再做什么 */
export function Guide() {
  const hosts = useQuery(hostsQuery(useEnv())).data?.length ?? 0
  const packages = useQuery(packagesQuery()).data?.length ?? 0
  const refresh = useRefresh()
  const [busy, setBusy] = useState(false)
  const sample = async () => {
    setBusy(true)
    if (await act(packageApi.addSamples, '示例包已放入安装包库')) await refresh('packages')
    setBusy(false)
  }
  const next = !hosts ? 0 : !packages ? 1 : 2
  const look = (i: number) => (next === i ? 'default' : 'outline')
  const steps: { name: string; text: string; done: boolean; action: ReactNode }[] = [
    {
      name: '接入机器',
      text: hosts
        ? `已接入 ${hosts} 台。`
        : '在机器上执行一条命令，或者填 SSH 账号，机器就归平台管。',
      done: hosts > 0,
      action: (
        <Button variant={look(0)} asChild>
          <Link to="/hosts" search={{ join: true }}>
            接入机器
          </Link>
        </Button>
      ),
    },
    {
      name: '加安装包',
      text: packages
        ? `库里有 ${packages} 个。`
        : '基础环境（数据库、ES、K8s）和产品都做成安装包。手上没有的话，先用示例包走一遍。',
      done: packages > 0,
      action: packages ? (
        <Button variant="outline" asChild>
          <Link to="/packages">去安装包库</Link>
        </Button>
      ) : (
        <>
          <Button variant={look(1)} loading={busy} onClick={() => void sample()}>
            放入示例包
          </Button>
          <Button variant="outline" asChild>
            <Link to="/packages">上传安装包</Link>
          </Button>
        </>
      ),
    },
    {
      name: '安装',
      text: '选软件、选机器、填几项设置，剩下的平台来做。先装基础环境，再装产品。',
      done: false,
      action:
        next < 2 ? (
          <Button variant="outline" disabled>
            安装软件
          </Button>
        ) : (
          <Button asChild>
            <Link to="/installs/new">安装软件</Link>
          </Button>
        ),
    },
  ]
  return (
    <Page title="安装部署" fill="screen">
      <Card className="flex min-h-0 overflow-y-auto p-8">
        <div className="m-auto w-full max-w-4xl space-y-8">
          <div className="space-y-1.5 text-center">
            <h2 className="font-display text-xl font-semibold">三步装好一套环境</h2>
            <p className="text-sm text-muted-foreground">这个环境里还没有装东西。</p>
          </div>
          <ol className="grid gap-5 sm:grid-cols-3">
            {steps.map((x, i) => (
              <li key={x.name} className="flex flex-col items-start gap-2.5 rounded-lg border p-6">
                <span
                  className={cn(
                    'flex size-7 items-center justify-center rounded-full bg-muted text-sm font-semibold tabular-nums',
                    x.done && 'bg-success-soft text-success',
                  )}
                >
                  {x.done ? <Check className="size-4" aria-label="已完成" /> : i + 1}
                </span>
                <span className="text-15 font-semibold">{x.name}</span>
                <p className="flex-1 text-sm leading-6 text-muted-foreground">{x.text}</p>
                <Can perm="operate">
                  <div className="mt-2 flex flex-wrap gap-2">{x.action}</div>
                </Can>
              </li>
            ))}
          </ol>
        </div>
      </Card>
    </Page>
  )
}
