import { useQuery } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { useMemo, useState } from 'react'
import { z } from 'zod'
import { confirm } from '@/components/common/confirm'
import { FormDialog } from '@/components/common/form-dialog'
import { CopyButton } from '@/components/common/misc'
import { DataTable, RowActions, type ColumnDef } from '@/components/data-table'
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
import { Field } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { useRefresh } from '@/hooks/use-refresh'
import { actOrStay } from '@/lib/act'
import { loadSession } from '@/modules/auth/session'
import { useAuthStore } from '@/stores/auth'
import type { User } from '@/types/api'
import { roles } from '@/types/dict'
import { settingsApi, usersQuery } from './api'

interface Fresh {
  username: string
  password: string
}

export function Users() {
  const me = useAuthStore((s) => s.me!.user)
  const query = useQuery(usersQuery())
  const [editing, setEditing] = useState<User | 'new' | null>(null)
  const [fresh, setFresh] = useState<Fresh | null>(null)
  const columns = useMemo<ColumnDef<User>[]>(() => {
    const reset = (u: User) =>
      confirm({
        title: `重设 ${u.username} 的密码？`,
        description: '原来的密码马上失效，这个用户在别处的登录也会退出。',
        confirmText: '重设',
        onConfirm: actOrStay(async () => {
          const { password } = await settingsApi.resetUser(u.id)
          setFresh({ username: u.username, password })
        }),
      })
    return [
      { accessorKey: 'username', header: '用户名', meta: { alwaysVisible: true } },
      { accessorKey: 'name', header: '姓名', cell: ({ row }) => row.original.name || '-' },
      { id: 'role', header: '角色', cell: ({ row }) => roles.label(row.original.role) },
      {
        id: 'state',
        header: '状态',
        cell: ({ row: { original: u } }) =>
          u.disabled ? (
            <StatusDot>已停用</StatusDot>
          ) : u.mustChange ? (
            <StatusDot tone="warning">还没改初始密码</StatusDot>
          ) : (
            <StatusDot tone="success">正常</StatusDot>
          ),
      },
      {
        id: 'actions',
        header: '操作',
        meta: { sticky: 'right', align: 'right', alwaysVisible: true },
        cell: ({ row: { original: u } }) => (
          <RowActions
            actions={[
              { label: '修改', onClick: () => setEditing(u) },
              { label: '重设密码', hidden: u.id === me.id, onClick: () => void reset(u) },
            ]}
          />
        ),
      },
    ]
  }, [me.id])
  return (
    <>
      <DataTable
        fill
        hideViewOptions
        columns={columns}
        data={query.data}
        getRowId={(u) => String(u.id)}
        loading={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        toolbar={<h2 className="pl-2 text-base font-semibold">用户</h2>}
        actions={
          <Button onClick={() => setEditing('new')}>
            <Plus />
            新建用户
          </Button>
        }
      />
      {editing === 'new' && <NewUser onClose={() => setEditing(null)} onDone={setFresh} />}
      {editing && editing !== 'new' && (
        <EditUser user={editing} self={editing.id === me.id} onClose={() => setEditing(null)} />
      )}
      <Dialog open={!!fresh} onOpenChange={(open) => !open && setFresh(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>把初始密码交给本人</DialogTitle>
            <DialogDescription>只显示这一次。第一次登录后，平台会要求改掉它。</DialogDescription>
          </DialogHeader>
          {fresh && (
            <DialogBody className="space-y-2 text-sm">
              <p>
                用户名：<b className="font-medium">{fresh.username}</b>
              </p>
              <p className="flex items-center gap-1">
                初始密码：<code className="font-mono font-medium">{fresh.password}</code>
                <CopyButton
                  text={`用户名 ${fresh.username}，初始密码 ${fresh.password}`}
                  label="复制用户名和密码"
                />
              </p>
            </DialogBody>
          )}
          <DialogFooter>
            <Button onClick={() => setFresh(null)}>知道了</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

const role = z.enum(['admin', 'operator', 'viewer'])
const roleOptions = roles.items.map((r) => ({
  value: r.value,
  label: r.label,
  description: r.description,
}))

const RoleField = () => (
  <Field name="role" label="角色">
    {(f) => <Select {...f} options={roleOptions} />}
  </Field>
)

const newSchema = z.object({
  username: z.string().trim().min(1, '请填用户名'),
  name: z.string().trim(),
  role,
})

function NewUser({ onClose, onDone }: { onClose: () => void; onDone: (v: Fresh) => void }) {
  const refresh = useRefresh()
  return (
    <FormDialog
      title="新建用户"
      submitText="新建用户"
      schema={newSchema}
      initial={{ username: '', name: '', role: 'operator' }}
      onClose={onClose}
      onSubmit={async (v) => {
        const { password } = await settingsApi.addUser(v)
        await refresh('users')
        onDone({ username: v.username, password })
      }}
    >
      <Field name="username" label="用户名" description="登录用，小写字母开头，可以有数字和 . _ -">
        {(f) => <Input {...f} autoFocus autoComplete="off" spellCheck={false} />}
      </Field>
      <Field name="name" label="姓名">
        {(f) => <Input {...f} />}
      </Field>
      <RoleField />
    </FormDialog>
  )
}

const editSchema = z.object({ name: z.string().trim(), role, disabled: z.boolean() })

function EditUser({ user, self, onClose }: { user: User; self: boolean; onClose: () => void }) {
  const refresh = useRefresh()
  return (
    <FormDialog
      title={`修改 ${user.username}`}
      schema={editSchema}
      initial={{ name: user.name, role: user.role, disabled: user.disabled }}
      onClose={onClose}
      onSubmit={async (v) => {
        await settingsApi.updateUser(user.id, v)
        await refresh('users')
        if (self) await loadSession(true)
      }}
    >
      <Field name="name" label="姓名">
        {(f) => <Input {...f} autoFocus />}
      </Field>
      <RoleField />
      {!self && (
        <Field name="disabled" label="停用" description="停用后不能登录，记录都留着">
          {(f) => <Switch checked={f.value} onCheckedChange={f.onChange} />}
        </Field>
      )}
    </FormDialog>
  )
}
