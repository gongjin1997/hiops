import { Plus } from 'lucide-react'
import { useState } from 'react'
import { z } from 'zod'
import { confirm } from '@/components/common/confirm'
import { FormDialog } from '@/components/common/form-dialog'
import { RowActions } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { Card, CardHeader, CardTitle } from '@/components/ui/card'
import { Field } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { actOrStay } from '@/lib/act'
import { loadSession } from '@/modules/auth/session'
import { useAuthStore } from '@/stores/auth'
import { chooseEnv } from '@/stores/env'
import type { Env } from '@/types/api'
import { settingsApi } from './api'

const schema = z.object({ name: z.string().trim().min(1, '请填名称').max(30, '最多 30 个字') })

export function Envs() {
  const envs = useAuthStore((s) => s.me!.envs)
  const [editing, setEditing] = useState<Env | null>(null)
  const remove = (e: Env) =>
    confirm({
      title: `删除环境“${e.name}”？`,
      description: '里面的软件都卸载了、机器都删了才能删。以前的操作记录会留着。',
      danger: true,
      onConfirm: actOrStay(async () => {
        await settingsApi.removeEnv(e.id)
        await loadSession(true)
      }, '已删除'),
    })
  return (
    <Card>
      <CardHeader className="items-center pb-2">
        <CardTitle>环境</CardTitle>
        <Button variant="outline" size="sm" onClick={() => setEditing({ id: '', name: '' })}>
          <Plus />
          新建环境
        </Button>
      </CardHeader>
      <ul className="divide-y border-t">
        {envs.map((e) => (
          <li key={e.id} className="flex min-h-11 items-center gap-2 pl-5 pr-3 text-sm">
            <span className="min-w-0 flex-1 truncate">{e.name}</span>
            <RowActions
              actions={[
                { label: '改名', onClick: () => setEditing(e) },
                {
                  label: '删除',
                  danger: true,
                  hidden: envs.length < 2,
                  onClick: () => void remove(e),
                },
              ]}
            />
          </li>
        ))}
      </ul>
      {editing && (
        <FormDialog
          title={editing.id ? '环境改名' : '新建环境'}
          schema={schema}
          initial={{ name: editing.name }}
          submitText={editing.id ? '保存' : '新建环境'}
          onClose={() => setEditing(null)}
          onSubmit={async ({ name }) => {
            const e = editing.id
              ? await settingsApi.renameEnv(editing.id, name)
              : await settingsApi.addEnv(name)
            await loadSession(true)
            if (!editing.id) chooseEnv(e.id)
          }}
        >
          <Field
            name="name"
            label="名称"
            description="例如 测试环境、生产环境。机器和安装按环境分开，右上角切换。"
          >
            {(f) => <Input {...f} autoFocus />}
          </Field>
        </FormDialog>
      )}
    </Card>
  )
}
