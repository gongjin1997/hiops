// 环境详情 · 应用分区（页面设计「环境管理」）。
import { useState } from 'react'

import { Plus } from 'lucide-react'
import type { Application } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { applicationKey } from '@/domain/ApplicationSelect/api'
import { useListState, useCursorPager } from '@/lib/list'
import { adminApi, useApplicationsPage } from '../api'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  Form,
  FormDrawer,
  useDraftChanges,
  Input,
  Mono,
  Notice,
  RowActions,
  StatusDot,
  Textarea,
  useConfirm,
} from '@/kit'

const AP = msg.admin.env.apps
const C = msg.admin.common

// 应用名和归档状态变更后，刷新配置文件分组及发布候选。
const settingsKeys = (env: string) => [[env, 'config', 'files'], applicationKey(env)]

export function EnvAppsSection({ envId, scope }: { envId: string; scope?: string }) {
  const perms = usePermissions(envId)
  const confirm = useConfirm()
  const canWrite = perms.has('env.settings:write') || perms.has('system.environment:write')
  const list = useListState()
  const apps = useApplicationsPage(envId, list.q, list.before, scope)
  const pager = useCursorPager(list, apps.data?.nextCursor)
  const [drawer, setDrawer] = useState<{ open: boolean; editing: Application | null }>({
    open: false,
    editing: null,
  })

  const toggleArchive = useAction(
    (app: Application) =>
      adminApi.saveApplication(envId, app.slug, {
        name: app.name,
        description: app.description,
        archived: !app.archived,
        revision: app.revision,
      }),
    {
      invalidate: settingsKeys(envId),
      success: AP.saved,
    },
  )

  const onArchive = (app: Application) => {
    if (!app.archived) {
      void confirm({
        title: AP.archiveConfirm(app.name),
        content: AP.archiveDesc,
        okText: AP.archive,
        warning: true,
        onOk: () => toggleArchive.mutateAsync(app),
      })
    } else {
      toggleArchive.mutate(app)
    }
  }

  const columns: Column<Application>[] = [
    {
      key: 'name',
      title: AP.cols.name,
      render: (_, r) => <span className="font-medium">{r.name}</span>,
    },
    { key: 'slug', title: AP.cols.slug, width: 148, render: (_, r) => <Mono>{r.slug}</Mono> },
    {
      key: 'status',
      title: AP.cols.status,
      width: 100,
      render: (_, r) => (
        <StatusDot tone={r.archived ? 'neutral' : 'success'}>
          {r.archived ? AP.archived : AP.active}
        </StatusDot>
      ),
    },
    {
      key: 'desc',
      title: AP.cols.description,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'ops',
      title: AP.cols.actions,
      width: 148,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: 'edit', label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
              {
                key: 'arch',
                label: r.archived ? AP.unarchive : AP.archive,
                onClick: () => onArchive(r),
              },
            ]}
          />
        ) : null,
    },
  ]

  if (apps.error) return <ErrorState error={apps.error} onRetry={() => void apps.refetch()} />
  return (
    <>
      <DataTable<Application>
        id="admin.envApps"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: AP.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: apps.dataUpdatedAt || undefined,
          onRefresh: () => void apps.refetch(),
          refreshing: apps.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({ open: true, editing: null })}>
              <Plus aria-hidden />
              {AP.add}
            </Button>
          ),
        }}
        variant="bare"
        rowKey={(r) => r.slug}
        columns={columns}
        data={apps.data?.items}
        cursor={pager}
        noFoot={!apps.isSuccess}
        query={apps}
        empty={{ title: list.filtered ? msg.common.noMatch : AP.emptyTitle }}
      />
      {drawer.open && (
        <AppDrawer
          envId={envId}
          editing={drawer.editing}
          onClose={() => setDrawer({ open: false, editing: null })}
        />
      )}
    </>
  )
}

function AppDrawer({
  envId,
  editing,
  onClose,
}: {
  envId: string
  editing: Application | null
  onClose: () => void
}) {
  const [form] = Form.useForm<{ slug: string; name: string; description: string }>()
  const draft = useDraftChanges()
  const save = useAction(
    (vals: { slug: string; name: string; description: string }) =>
      adminApi.saveApplication(envId, editing ? editing.slug : vals.slug.trim(), {
        name: vals.name.trim(),
        description: vals.description.trim(),
        archived: editing?.archived ?? false,
        revision: editing?.revision ?? 0,
      }),
    {
      invalidate: settingsKeys(envId),
      success: AP.saved,
      form,
      errorToast: false,
      onSuccess: onClose,
    },
  )

  return (
    <FormDrawer
      open
      dirty={draft.dirty}
      size={480}
      title={editing ? AP.editTitle(editing.name) : AP.add}
      submitText={editing ? C.save : C.create}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        onValuesChange={draft.markDirty}
        scrollToFirstError
        onFinish={(values) => {
          if (!save.isPending) save.mutate(values)
        }}
        initialValues={
          editing
            ? { slug: editing.slug, name: editing.name, description: editing.description ?? '' }
            : { slug: '', name: '', description: '' }
        }
      >
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item
          name="slug"
          label={AP.slugLabel}
          rules={[{ required: true, message: AP.slugRequired }]}
        >
          <Input placeholder={AP.slugPlaceholder} disabled={!!editing} maxLength={64} />
        </Form.Item>
        <Form.Item
          name="name"
          label={AP.nameLabel}
          rules={[{ required: true, message: AP.nameRequired }]}
        >
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="description" label={AP.descLabel}>
          <Textarea rows={3} maxLength={500} />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
