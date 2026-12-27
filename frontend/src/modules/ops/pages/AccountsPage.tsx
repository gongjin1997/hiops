// 执行账号（页面设计「执行账号」，列表模式）：管理环境执行账号，凭据加密保存只写不读。
import { useLayoutEffect, useRef, useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, useEnvironments, useRequiredEnvId, type Environment } from '@/lib/env'
import { ApiError, isApiError } from '@/lib/request/errors'
import { useDisplayedPage, useListState } from '@/lib/list'
import { useAction, errorText } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import {
  createExecutionAccount,
  deleteExecutionAccount,
  opsKeys,
  useExecutionAccount,
  useExecutionAccountPage,
  type ExecutionAccount,
} from '../api'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  ErrorState,
  Form,
  FormDrawer,
  Input,
  Mono,
  NameLink,
  Notice,
  PageLoading,
  RowActions,
  StatusDot,
  Tag,
  Textarea,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const A = msg.ops.accounts

interface AccountFormValues {
  name: string
  username: string
  authKind: string
  secret?: string
  description?: string
}

const labels = {
  name: A.name,
  username: A.username,
  authKind: A.authKind,
  secret: A.secret,
  description: A.description,
}
type Field = keyof AccountFormValues

function access(env: string, nav?: Navigation, me?: Me, envs?: Environment[]) {
  const user = me?.user
  const app = envs?.find((e) => e.id === env)?.appId
  if (
    !user?.id ||
    !app ||
    !nav ||
    nav.environmentId !== env ||
    !nav.permissions?.includes('ops.record:read')
  )
    return
  const canWrite = nav.permissions.includes('ops.account:write')
  return { canWrite, key: JSON.stringify([env, app, user.subjectType, user.id, canWrite]) }
}

// 仅允许当前表单实际可见的键。响应原文、未知字段名及凭据都不进入 mutation 状态。
function feedback(err: unknown, authKind: string) {
  const status = isApiError(err) ? err.status : 0
  const issues = isApiError(err) && status === 422 ? err.fieldErrors : []
  const fields = issues.flatMap((issue) => {
    const field = issue.field
    if (!Object.hasOwn(labels, field) || (field === 'secret' && authKind === 'os_user')) return []
    const label = labels[field as Field]
    return [
      {
        field,
        message:
          field === 'name' || field === 'username'
            ? msg.common.fieldRequired(label)
            : label + msg.common.titleSep + msg.ops.accountChoice.changed,
      },
    ]
  })
  const banner = !fields.length || fields.length !== issues.length
  const hint =
    status === 500
      ? errorText(err)
      : status === 403
        ? msg.ops.accountChoice.contact
        : status === 401
          ? msg.common.errors.sessionEnded
          : status === 422
            ? msg.ops.accountChoice.changed
            : status
              ? msg.common.errors.operationFailed(status)
              : msg.common.errors.network
  return new ApiError(status, hint, '', { fields, banner })
}

export function AccountsPage() {
  const env = useRequiredEnvId()
  const nav = useNavigation(env)
  const me = useMe()
  const envs = useEnvironments()
  const session =
    !nav.error && !me.error && !envs.error && access(env, nav.data, me.data, envs.data)
  if (!session) {
    if (me.isLoading || nav.isLoading || envs.isLoading) return <PageLoading />
    return <Notice type="warning">{msg.ops.accountChoice.denied}</Notice>
  }
  return <Accounts key={session.key} env={env} scope={session.key} canWrite={session.canWrite} />
}

function Accounts({ env, scope, canWrite }: { env: string; scope: string; canWrite: boolean }) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const list = useListState()
  const active = useRef(false)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])
  const current = () => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const me = client.getQueryState<Me>(authKeys.me)
    const envs = client.getQueryState<Environment[]>(envKeys.list)
    return (
      active.current &&
      !nav?.error &&
      !me?.error &&
      !envs?.error &&
      access(env, nav?.data, me?.data, envs?.data)?.key === scope
    )
  }
  const query = useExecutionAccountPage(env, scope, list.page, list.pageSize, list.q)
  const data = query.error || query.isFetching ? undefined : query.data
  const display = useDisplayedPage(scope, data, query.isFetching && !query.error)
  const status = isApiError(query.error) ? query.error.status : undefined
  const invalidPage = status === 400
  const denied = status === 401 || status === 403 || status === 404
  // 其他人删掉了尾页，或从过期链接打开时，按服务端总数回到有效页。
  useLayoutEffect(() => {
    if (!data || data.items.length || list.page <= 1) return
    list.setPage(Math.max(1, Math.ceil(data.total / list.pageSize)))
  }, [data, list])
  const [open, setOpen] = useState(false)
  const [selected, select] = useState('')
  useLayoutEffect(() => {
    if (selected && !data?.items.some((row) => row.id === selected)) select('')
  }, [data, selected])
  const [form] = Form.useForm<AccountFormValues>()
  const [banner, setBanner] = useState('')
  const locked = useRef(false)
  useLayoutEffect(() => {
    if (denied && open) {
      form.resetFields()
      setOpen(false)
    }
  }, [denied, open, form])

  // 不把表单值传给 mutate。失败只保留非敏感草稿，成功后重新读取本环境账号。
  const create = useAction(
    async () => {
      if (!current() || !canWrite || !open) throw new Error(msg.ops.accountChoice.changed)
      const v = form.getFieldsValue()
      const name = v.name.trim()
      const username = v.username.trim()
      try {
        const account = await createExecutionAccount(env, {
          name,
          username,
          authKind: v.authKind,
          secret: v.authKind === 'os_user' ? undefined : v.secret || undefined,
          description: v.description?.trim() || undefined,
        })
        if (!current()) throw new Error(msg.ops.accountChoice.changed)
        if (
          !account?.id ||
          account.envId !== env ||
          account.name !== name ||
          account.username !== username ||
          account.authKind !== v.authKind ||
          'secret' in account
        )
          throw new ApiError(409, '')
        return account.id
      } catch (err) {
        if (!current()) throw new Error(msg.ops.accountChoice.changed)
        form.resetFields(['secret'])
        throw feedback(err, v.authKind)
      }
    },
    {
      form,
      errorToast: false,
      invalidate: () => (current() ? [opsKeys.accounts(env)] : []),
    },
  )

  // 等提交锁解除、表单字段重新启用后再聚焦。
  useLayoutEffect(() => {
    const failure = create.error
    if (!open || create.isPending || !isApiError(failure) || !failure.fieldErrors.length) return
    const field = failure.fieldErrors[0].field as Field
    form.scrollToField(field, { block: 'center', focus: true })
  }, [create.error, create.isPending, open, form])

  const submit = () => {
    if (locked.current || !current() || !canWrite || !open) return
    locked.current = true
    setBanner('')
    create.mutate(undefined, {
      onSuccess: () => {
        if (!current()) return
        form.resetFields()
        setOpen(false)
        if (list.filtered || list.page !== 1) list.reset()
        void toast.success(A.created)
      },
      onError: (error) => {
        if (!current() || !isApiError(error)) return
        if (error.details.banner) setBanner(error.message)
      },
      onSettled: () => {
        locked.current = false
      },
    })
  }

  const del = useAction((id: string) => deleteExecutionAccount(env, id), {
    invalidate: [opsKeys.accounts(env)],
    success: A.removed,
  })

  const cols: Column<ExecutionAccount>[] = [
    {
      key: 'name',
      title: A.cols.name,
      render: (_, row) => (
        <NameLink disabled={!data} pressed={row.id === selected} onClick={() => select(row.id)}>
          {row.name}
        </NameLink>
      ),
    },
    {
      key: 'user',
      title: A.cols.username,
      width: 136,
      render: (_, r) => <Mono>{r.username}</Mono>,
    },
    {
      key: 'kind',
      title: A.cols.authKind,
      width: 116,
      render: (_, r) => <Tag>{labelOf(A.authKinds, r.authKind, 'ops.authKind')}</Tag>,
    },
    {
      key: 'sec',
      title: A.cols.secret,
      width: 116,
      render: (_, r) => (
        <StatusDot tone={r.hasSecret ? 'success' : 'neutral'}>
          {r.hasSecret ? A.hasSecret : A.noSecret}
        </StatusDot>
      ),
    },
    {
      key: 'desc',
      title: A.cols.description,
      dataIndex: 'description',
      ellipsis: true,
      render: (v) => (v ? String(v) : msg.common.empty),
    },
    {
      key: 'upd',
      title: A.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: A.cols.actions,
      width: 92,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite
              ? {
                  key: 'del',
                  label: A.remove,
                  disabled: !data,
                  disabledReason: msg.common.loading,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: A.removeTitle(r.name),
                      content: A.removeBody,
                      okText: A.remove,
                      danger: true,
                      onOk: () => del.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<ExecutionAccount>
        id="ops.accounts"
        columns={cols}
        data={display?.items}
        total={display?.total}
        page={display?.page ?? list.page}
        pageSize={display?.pageSize ?? list.pageSize}
        onPageChange={data ? list.setPage : undefined}
        rowKey={(r) => r.id}
        query={{
          isLoading: query.isFetching,
          isFetching: query.isFetching,
          error: query.error,
          refetch: invalidPage ? list.reset : query.refetch,
        }}
        noFoot={!display}
        empty={list.filtered ? { title: A.noMatch } : { title: A.empty, description: A.emptyDesc }}
        toolbar={{
          search: {
            value: list.q,
            onChange: (q) => {
              if (current()) list.setQ(q)
            },
            placeholder: A.search,
          },
          filtered: list.filtered || invalidPage,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions:
            canWrite && data ? (
              <Button
                onClick={() => {
                  setBanner('')
                  create.reset()
                  setOpen(true)
                }}
              >
                <Plus />
                {A.add}
              </Button>
            ) : undefined,
        }}
      />
      {selected && data && (
        <AccountDetail
          key={selected}
          id={selected}
          env={env}
          scope={scope}
          close={() => select('')}
          refresh={query.refetch}
        />
      )}
      <FormDrawer
        open={open && canWrite && !denied}
        title={A.addTitle}
        size={480}
        submitting={create.isPending}
        onClose={() => {
          if (locked.current) return
          form.resetFields()
          setBanner('')
          setOpen(false)
        }}
        onSubmit={() => {
          if (!locked.current) form.submit()
        }}
      >
        {banner && <Notice type="error">{banner}</Notice>}
        <Form
          form={form}
          disabled={create.isPending}
          clearOnDestroy
          initialValues={{ authKind: 'os_user' }}
          onFinish={submit}
          scrollToFirstError={{ block: 'center', focus: true }}
          onValuesChange={(changed) => {
            if (Object.hasOwn(changed, 'authKind')) form.resetFields(['secret'])
            if (banner) setBanner('')
          }}
        >
          <Form.Item
            name="name"
            label={A.name}
            rules={[
              { required: true, whitespace: true, message: msg.common.fieldRequired(A.name) },
            ]}
          >
            <Input />
          </Form.Item>
          <Form.Item
            name="username"
            label={A.username}
            rules={[
              { required: true, whitespace: true, message: msg.common.fieldRequired(A.username) },
            ]}
            extra={A.osUserOnly}
          >
            <Input />
          </Form.Item>
          {/* A-12：执行时节点代理切换到这个系统用户，口令和 SSH 私钥从来没被用到，新建时不再提供 */}
          <Form.Item name="authKind" hidden>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={A.description}>
            <Textarea rows={2} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  )
}

function AccountDetail({
  env,
  scope,
  id,
  close,
  refresh,
}: {
  env: string
  scope: string
  id: string
  close: () => void
  refresh: () => void
}) {
  const query = useExecutionAccount(env, scope, id)
  const account = query.isFetching || query.error ? undefined : query.data
  const status = isApiError(query.error) ? query.error.status : undefined
  useLayoutEffect(() => {
    if (status === 401 || status === 403 || status === 404) {
      void toast.warning(status === 404 ? A.gone : msg.ops.accountChoice.denied)
      refresh()
    }
  }, [status, refresh])
  return (
    <FormDrawer open readOnly size={480} title={A.detail} onClose={close} onSubmit={close}>
      {query.error ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : !account ? (
        <PageLoading />
      ) : (
        <DescriptionList
          columns={1}
          items={[
            { label: A.id, value: <CopyText value={account.id} /> },
            { label: A.name, value: account.name },
            { label: A.username, value: <Mono>{account.username}</Mono> },
            { label: A.authKind, value: labelOf(A.authKinds, account.authKind, 'ops.authKind') },
            { label: A.cols.secret, value: account.hasSecret ? A.hasSecret : A.noSecret },
            { label: A.description, value: account.description || msg.common.empty },
            { label: A.cols.updatedAt, value: <Time value={account.updatedAt} /> },
          ]}
        />
      )}
    </FormDrawer>
  )
}
