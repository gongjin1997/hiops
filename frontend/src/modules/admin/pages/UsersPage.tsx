// 用户管理列表（页面设计「用户管理」，列表模式）：仅用户列表，不显示已下线的用户组、服务账号和角色权限（D24）。
import { useEffect, useMemo, useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useMe, usePermissions } from '@/lib/auth'
import { hueOf } from '@/lib/kind'
import { useListState, localPage } from '@/lib/list'
import { labelOf } from '@/lib/status'
import { errorText, useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { formatTime } from '@/lib/format'
import {
  adminApi,
  adminKeys,
  useAdminAccounts,
  type AccountCredentialResult,
  type AdminAccount,
} from '../api'
import { AccountStatus } from '../sections/AccountStatus'
import { accountDisplayStatus } from '../util'
import {
  Avatar,
  Button,
  type Column,
  DataTable,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Modal,
  Mono,
  NameLink,
  Notice,
  OneTimeSecret,
  RowActions,
  Switch,
  Tag,
  useConfirm,
} from '@/kit'

const U = msg.admin.users
const C = msg.admin.common

interface IssuedSecret {
  name: string
  secret: string
  expiresAt: string
}

export function UsersPage() {
  const me = useMe()
  const perms = usePermissions(undefined)
  const confirm = useConfirm()
  const canWrite = perms.has('system.user:write')
  const list = useListState({ filterKeys: ['status', 'role'] })
  const accounts = useAdminAccounts()

  const [drawer, setDrawer] = useState<{ open: boolean; editing: AdminAccount | null }>({
    open: false,
    editing: null,
  })
  const [issuedSecret, setIssuedSecret] = useState<IssuedSecret | null>(null)
  const [now] = useState(() => Date.now())

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase()
    const st = list.filters.status
    const role = list.filters.role
    return (accounts.data ?? []).filter((a) => {
      if (st && accountDisplayStatus(a, now) !== st) return false
      if (role === 'admin' && !a.isAdmin) return false
      if (role === 'member' && a.isAdmin) return false
      if (!kw) return true
      return a.name.toLowerCase().includes(kw) || a.username.toLowerCase().includes(kw)
    })
  }, [accounts.data, list.q, list.filters.status, list.filters.role, now])

  const toggleStatus = useAction(
    (a: AdminAccount) => adminApi.updateAccount(a.id, { enabled: a.status === 'disabled' }),
    {
      invalidate: [adminKeys.accounts],
      success: (_, a) => (a.status === 'disabled' ? U.enabledMsg : U.disabledMsg),
    },
  )

  const unlock = useAction((id: string) => adminApi.unlockAccount(id), {
    invalidate: [adminKeys.accounts],
    success: U.unlocked,
  })

  const revokeAll = useAction((id: string) => adminApi.revokeAllSessions(id), {
    success: U.sessionsRevoked,
  })

  // 重设密码（页面设计「用户管理」）：平台生成新的临时密码，只显示一次；原密码立即失效、全部会话退出
  const resetCred = useAction((a: AdminAccount) => adminApi.resetAccountCredential(a.id), {
    invalidate: [adminKeys.accounts],
    errorToast: false,
    onSuccess: (res: AccountCredentialResult, a: AdminAccount) => {
      setIssuedSecret({ name: a.name, secret: res.temporaryPassword, expiresAt: res.expiresAt })
    },
  })

  const columns: Column<AdminAccount>[] = [
    {
      key: 'name',
      title: U.cols.name,
      render: (_, r) => (
        <NameLink
          icon={<Avatar name={r.name} size="xs" />}
          to={`/console/admin/users/${enc(r.id)}/profile`}
        >
          {r.name}
        </NameLink>
      ),
    },
    {
      key: 'username',
      title: U.cols.username,
      width: 168,
      render: (_, r) => <Mono>{r.username}</Mono>,
    },
    {
      key: 'status',
      title: U.cols.status,
      width: 208,
      render: (_, r) => <AccountStatus account={r} now={now} />,
    },
    {
      key: 'source',
      title: U.cols.source,
      width: 108,
      render: (_, r) => (
        <Tag hue={hueOf('account', r.credentialType)}>
          {labelOf(U.sources, r.credentialType, 'admin.userSource')}
        </Tag>
      ),
    },
    {
      key: 'isAdmin',
      title: U.cols.isAdmin,
      width: 120,
      render: (_, r) =>
        r.isAdmin ? <Tag hue={hueOf('level', 'platform')}>{U.platformAdmin}</Tag> : U.member,
    },
    ...(canWrite
      ? [
          {
            key: 'ops',
            title: U.cols.actions,
            width: 156,
            render: (_: unknown, r: AdminAccount) => {
              const isSelf = me.data?.user.id === r.id
              return (
                <RowActions
                  actions={[
                    {
                      key: 'edit',
                      label: C.edit,
                      onClick: () => setDrawer({ open: true, editing: r }),
                    },
                    {
                      key: 'reset',
                      label: U.resetPwd,
                      disabled: isSelf || r.status === 'disabled',
                      disabledReason: isSelf ? U.selfBlocked : U.resetDisabledBlocked,
                      onClick: () =>
                        void confirm({
                          title: U.resetTitle(r.name),
                          content: U.resetBody,
                          okText: U.resetOk,
                          warning: true,
                          onOk: () => resetCred.mutateAsync(r),
                        }),
                    },
                    accountDisplayStatus(r, now) === 'locked' && {
                      key: 'unlock',
                      label: U.unlock,
                      onClick: () => unlock.mutate(r.id),
                    },
                    {
                      key: 'toggle',
                      label: r.status === 'disabled' ? U.enable : U.disable,
                      danger: r.status !== 'disabled',
                      disabled: isSelf,
                      disabledReason: U.selfBlocked,
                      onClick: () =>
                        void confirm({
                          title:
                            r.status === 'disabled'
                              ? U.enableTitle(r.name)
                              : U.disableTitle(r.name),
                          content: r.status === 'disabled' ? U.enableBody : U.disableBody,
                          okText: r.status === 'disabled' ? U.enable : U.disable,
                          danger: r.status !== 'disabled',
                          warning: r.status === 'disabled',
                          onOk: () => toggleStatus.mutateAsync(r),
                        }),
                    },
                    {
                      key: 'revoke',
                      label: U.revokeSessions,
                      danger: true,
                      onClick: () =>
                        void confirm({
                          title: U.revokeTitle(r.name),
                          content: U.revokeBody,
                          okText: U.revokeSessions,
                          danger: true,
                          onOk: () => revokeAll.mutateAsync(r.id),
                        }),
                    },
                  ]}
                />
              )
            },
          },
        ]
      : []),
  ]

  return (
    <>
      <DataTable<AdminAccount>
        id="admin.users"
        rowKey={(r) => r.id}
        columns={columns}
        {...localPage(list, rows)}
        query={accounts}
        empty={
          list.filtered
            ? {
                title: U.noMatch,
                action: (
                  <Button variant="outline" size="sm" onClick={list.reset}>
                    {msg.common.reset}
                  </Button>
                ),
              }
            : { title: U.emptyTitle }
        }
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: U.search },
          filters: [
            {
              key: 'status',
              label: U.statusFilter,
              value: list.filters.status,
              onChange: (v) => list.setFilter('status', v),
              options: Object.entries(U.statuses).map(([value, label]) => ({ value, label })),
            },
            {
              key: 'role',
              label: U.roleFilter,
              value: list.filters.role,
              onChange: (v) => list.setFilter('role', v),
              options: [
                { value: 'admin', label: U.platformAdmin },
                { value: 'member', label: U.member },
              ],
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: accounts.dataUpdatedAt || undefined,
          onRefresh: () => void accounts.refetch(),
          refreshing: accounts.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({ open: true, editing: null })}>
              <Plus aria-hidden />
              {U.create}
            </Button>
          ),
        }}
      />
      <UserFormDrawer
        open={drawer.open}
        editing={drawer.editing}
        isSelf={!!drawer.editing && me.data?.user.id === drawer.editing.id}
        onClose={() => setDrawer({ open: false, editing: null })}
        onCreated={(issued) => setIssuedSecret(issued)}
      />
      <Modal
        open={!!issuedSecret}
        title={issuedSecret ? U.tempSecretTitle(issuedSecret.name) : ''}
        onClose={() => setIssuedSecret(null)}
        maskClosable={false}
        footer={<Button onClick={() => setIssuedSecret(null)}>{U.tempSecretDone}</Button>}
        width={520}
      >
        {issuedSecret && (
          <OneTimeSecret
            secret={issuedSecret.secret}
            warning={U.tempSecretWarning(formatTime(issuedSecret.expiresAt))}
          />
        )}
      </Modal>
    </>
  )
}

interface UserFormVals {
  username: string
  name: string
  email: string
  isAdmin: boolean
}

function UserFormDrawer({
  open,
  editing,
  isSelf,
  onClose,
  onCreated,
}: {
  open: boolean
  editing: AdminAccount | null
  isSelf: boolean
  onClose: () => void
  onCreated: (issued: IssuedSecret) => void
}) {
  const [form] = Form.useForm<UserFormVals>()
  const draft = useDraftChanges(open)

  useEffect(() => {
    if (!open) return
    if (editing) {
      form.setFieldsValue({
        username: editing.username,
        name: editing.name,
        email: editing.email ?? '',
        isAdmin: editing.isAdmin,
      })
    } else {
      form.setFieldsValue({
        username: '',
        name: '',
        email: '',
        isAdmin: false,
      })
    }
  }, [open, editing, form])

  const save = useAction(
    async (vals: UserFormVals) => {
      if (editing) {
        return adminApi.updateAccount(editing.id, {
          name: vals.name.trim(),
          isAdmin: isSelf ? undefined : vals.isAdmin,
        })
      }
      const res = await adminApi.createAccount({
        username: vals.username.trim(),
        name: vals.name.trim(),
        email: vals.email.trim() || undefined,
        isAdmin: vals.isAdmin,
      })
      return { name: vals.name.trim(), secret: res.temporaryPassword, expiresAt: res.expiresAt }
    },
    {
      invalidate: [adminKeys.accounts],
      success: editing ? U.updated : U.created,
      form,
      errorToast: false,
      onSuccess: (out) => {
        onClose()
        if (!editing && out && typeof out === 'object' && 'secret' in out) onCreated(out)
      },
    },
  )

  return (
    <FormDrawer
      open={open}
      dirty={draft.dirty}
      size={480}
      title={editing ? U.editTitle(editing.name) : U.create}
      submitText={editing ? C.save : C.create}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        scrollToFirstError
        onValuesChange={draft.markDirty}
        onFinish={(values) => {
          if (!save.isPending) save.mutate(values)
        }}
      >
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item
          name="username"
          label={U.form.username}
          rules={[{ required: true, message: U.form.usernameRequired }]}
        >
          <Input
            placeholder={U.form.usernamePlaceholder}
            disabled={!!editing}
            maxLength={32}
            autoComplete="off"
          />
        </Form.Item>
        <Form.Item
          name="name"
          label={U.form.name}
          rules={[{ required: true, message: U.form.nameRequired }]}
        >
          <Input placeholder={U.form.namePlaceholder} maxLength={64} />
        </Form.Item>
        {!editing && (
          <Form.Item name="email" label={U.form.email}>
            <Input placeholder={U.form.emailPlaceholder} maxLength={128} />
          </Form.Item>
        )}
        <Form.Item
          name="isAdmin"
          label={U.form.isAdmin}
          valuePropName="checked"
          extra={U.form.isAdminHelp}
        >
          <Switch disabled={isSelf} />
        </Form.Item>
        {!editing && <Notice type="info">{U.form.tempNotice}</Notice>}
      </Form>
    </FormDrawer>
  )
}
