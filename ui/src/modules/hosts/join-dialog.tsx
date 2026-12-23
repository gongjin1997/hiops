import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { z } from 'zod'
import { CodeBlock } from '@/components/common/misc'
import { PasswordInput } from '@/components/common/password-input'
import { QueryBoundary } from '@/components/common/states'
import { StatusDot } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field, Form, FormGrid } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import { useRefresh } from '@/hooks/use-refresh'
import { defineDict } from '@/lib/dict'
import { errorMessage } from '@/lib/http'
import { useAuthStore } from '@/stores/auth'
import { useEnv } from '@/stores/env'
import type { Host } from '@/types/api'
import { parseAddresses, serverAddresses } from './addresses'
import { hostApi } from './api'

/** 接入机器：在机器上执行一条命令，或者由平台用 SSH 登录过去接。接进来的马上显示在下面 */
export function JoinDialog({
  hosts,
  onClose,
  onInstall,
}: {
  hosts: Host[]
  onClose: () => void
  onInstall: () => void
}) {
  const me = useAuthStore((s) => s.me)
  const env = useEnv()
  const options = serverAddresses(window.location.origin, me?.addresses ?? [])
  const [server, setServer] = useState(options[0])
  const [before] = useState(() => new Set(hosts.map((h) => h.id))) // 打开时已经有的
  const fresh = hosts.filter((h) => !before.has(h.id))
  const refresh = useRefresh()
  useEffect(() => {
    const t = window.setInterval(() => void refresh('hosts'), 2000)
    return () => window.clearInterval(t)
  }, [refresh])
  const where = me && me.envs.length > 1 ? `到“${me.envs.find((e) => e.id === env)?.name}”` : ''
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>接入机器{where}</DialogTitle>
          <DialogDescription>
            机器上只装一个节点程序，由它主动连平台，机器不用开放端口。
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4 pb-5">
          <div className="flex flex-wrap items-center gap-2 text-sm">
            机器用这个地址找平台，要能访问到
            <Select
              aria-label="平台地址"
              className="min-w-56"
              value={server}
              onChange={(v) => v && setServer(v)}
              options={options.map((v) => ({ value: v, label: v }))}
            />
          </div>
          <Tabs defaultValue="command">
            <TabsList>
              <TabsTrigger value="command">在机器上执行命令</TabsTrigger>
              <TabsTrigger value="ssh">用 SSH 批量接入</TabsTrigger>
            </TabsList>
            <TabsContent value="command" forceMount className="data-[state=inactive]:hidden">
              <JoinCommand env={env} server={server} />
            </TabsContent>
            <TabsContent value="ssh" forceMount className="data-[state=inactive]:hidden">
              <JoinSSH env={env} server={server} />
            </TabsContent>
          </Tabs>
          {fresh.length > 0 && (
            <div role="status" className="rounded-lg border bg-muted/40 px-4 py-3">
              <div className="mb-2 text-sm font-medium">接进来了 {fresh.length} 台</div>
              <ul className="space-y-1.5">
                {fresh.map((h) => (
                  <li key={h.id} className="flex flex-wrap items-center gap-x-4 text-sm">
                    <StatusDot tone={h.online ? 'success' : 'info'}>{h.name}</StatusDot>
                    <span className="text-13 text-muted-foreground">
                      {h.ip} · {h.facts.os} · {h.facts.arch}
                    </span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </DialogBody>
        {fresh.length > 0 && (
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>
              完成
            </Button>
            <Button onClick={onInstall}>去安装软件</Button>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  )
}

function JoinCommand({ env, server }: { env: string; server: string }) {
  const token = useQuery({
    queryKey: ['join', env],
    queryFn: () => hostApi.joinToken(env),
    staleTime: Infinity,
    gcTime: 0,
  })
  const secure = server.startsWith('https:')
  return (
    <QueryBoundary query={token}>
      {({ token: t }) => (
        <div className="space-y-3 text-sm">
          <p>
            登录要接入的机器，执行下面这条命令。几台机器用同一条，以后再接也是它，别发给不相干的人。
          </p>
          <CodeBlock
            tone="dark"
            language="bash"
            code={`curl --noproxy '*' -fsSL${secure ? 'k' : ''} ${server}/join/${t} | sh`}
          />
          <p className="text-13 text-muted-foreground">
            程序装在 /opt/hiops-agent。不是 root 时会用 sudo。机器有多个 IP 时，在命令最后加上 -s --
            --ip 地址，指定用哪个。
          </p>
          <p className="text-13 text-muted-foreground">
            机器上没有 curl 的话，竖线前面换成 wget --no-proxy {secure && '--no-check-certificate '}
            -qO- 和同一个网址。
          </p>
        </div>
      )}
    </QueryBoundary>
  )
}

interface Machine {
  address: string
  state: 'waiting' | 'doing' | 'ok' | 'failed'
  error?: string
}
const states = defineDict<Machine['state']>([
  { value: 'waiting', label: '排队', tone: 'neutral' },
  { value: 'doing', label: '正在接入', tone: 'info' },
  { value: 'ok', label: '已接入', tone: 'success' },
  { value: 'failed', label: '没接上', tone: 'danger' },
])

const schema = z
  .object({
    addresses: z.string().trim().min(1, '请填机器地址'),
    user: z.string().trim().min(1, '请填用户名'),
    by: z.enum(['password', 'key']),
    password: z.string(),
    key: z.string(),
  })
  .superRefine((v, ctx) => {
    if (v.by === 'password' && !v.password)
      ctx.addIssue({ code: 'custom', path: ['password'], message: '请填密码' })
    if (v.by === 'key' && !v.key.trim())
      ctx.addIssue({ code: 'custom', path: ['key'], message: '请贴上私钥' })
  })
type Values = z.infer<typeof schema>

function JoinSSH({ env, server }: { env: string; server: string }) {
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { addresses: '', user: 'root', by: 'password', password: '', key: '' },
  })
  const by = useWatch({ control: form.control, name: 'by' })
  const [list, setList] = useState<Machine[]>([])
  const busy = form.formState.isSubmitting
  const results = useRef<HTMLUListElement>(null)
  useEffect(() => results.current?.scrollIntoView({ block: 'nearest' }), [list]) // 屏幕矮时结果在下面，自动滚到

  const start = async (v: Values) => {
    const done = new Set(list.filter((m) => m.state === 'ok').map((m) => m.address)) // 再点一次只接没接上的
    const all: Machine[] = parseAddresses(v.addresses).map((address) => ({
      address,
      state: done.has(address) ? 'ok' : 'waiting',
    }))
    const show = (address: string, next: Partial<Machine>) =>
      setList((old) => old.map((m) => (m.address === address ? { ...m, ...next } : m)))
    setList(all)
    const queue = all.filter((m) => m.state !== 'ok')
    const work = async () => {
      for (let m = queue.shift(); m; m = queue.shift()) {
        const { address } = m
        show(address, { state: 'doing' })
        try {
          await hostApi.joinOverSSH({
            env,
            server,
            address,
            user: v.user,
            password: v.password,
            key: v.by === 'key' ? v.key : '',
          })
          show(address, { state: 'ok' })
        } catch (e) {
          show(address, { state: 'failed', error: errorMessage(e) })
        }
      }
    }
    await Promise.all(Array.from({ length: 5 }, work)) // 同时接 5 台
  }
  return (
    <Form form={form} onSubmit={start}>
      <FormGrid>
        <Field<Values, 'addresses'>
          name="addresses"
          label="机器地址"
          description="一行一个。连着的一段写成 10.0.0.11-15；SSH 端口不是 22 就写成 10.0.0.11:2222"
        >
          {(f) => <Textarea {...f} rows={by === 'key' ? 11 : 8} autoFocus spellCheck={false} />}
        </Field>
        <div className="space-y-4">
          <Field<Values, 'user'>
            name="user"
            label="用户名"
            description="不是 root 的话，要能用 sudo"
          >
            {(f) => <Input {...f} autoComplete="off" spellCheck={false} />}
          </Field>
          <Field<Values, 'by'> name="by" label="登录方式">
            {(f) => (
              <Select
                {...f}
                options={[
                  { value: 'password', label: '密码' },
                  { value: 'key', label: '私钥' },
                ]}
              />
            )}
          </Field>
          {by === 'key' && (
            <Field<Values, 'key'> name="key" label="私钥">
              {(f) => (
                <Textarea
                  {...f}
                  rows={3}
                  spellCheck={false}
                  placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                />
              )}
            </Field>
          )}
          <Field<Values, 'password'>
            name="password"
            label={by === 'key' ? '私钥的密码，或者 sudo 密码' : '密码'}
          >
            {(f) => (
              <PasswordInput
                {...f}
                autoComplete="new-password"
                placeholder={by === 'key' ? '没有就空着' : undefined}
              />
            )}
          </Field>
        </div>
      </FormGrid>
      <p className="text-13 text-muted-foreground">
        密码和私钥只在这一次用，不保存。第一次连接，平台不核对机器的 SSH 指纹。
      </p>
      <Button type="submit" loading={busy}>
        {list.some((m) => m.state === 'failed') && !busy ? '再接没接上的' : '开始接入'}
      </Button>
      {list.length > 0 && (
        <ul ref={results} role="status" className="space-y-1.5 rounded-lg border px-4 py-3">
          {list.map((m) => (
            <li key={m.address} className="flex flex-wrap items-baseline gap-x-4 text-sm">
              <span className="min-w-32 tabular-nums">{m.address}</span>
              <StatusDot tone={states.tone(m.state)}>{states.label(m.state)}</StatusDot>
              {m.error && <span className="text-13 text-muted-foreground">{m.error}</span>}
            </li>
          ))}
        </ul>
      )}
    </Form>
  )
}
