// 环境详情 · 部署目标与应用分区（docs/design/页面设计.md 7.7）：不暴露已废弃的受保护审批开关（D24）。
import { useState } from 'react'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { errorText, useAction } from '@/lib/query/action'
import { adminApi, adminKeys, useEnvSettings, type EnvApp, type EnvTarget } from '../api'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  Form,
  FormDrawer,
  Input,
  Mono,
  Notice,
  RowActions,
  StatusDot,
  Textarea,
  useConfirm,
} from '@/kit'

const T = msg.admin.env.targets
const AP = msg.admin.env.apps
const C = msg.admin.common

type SectionProps = { envId: string; scope?: string }

function settingsKeys(env: string, field: 'environment' | 'application') {
  // 配置文件的 useDeployTargets 与业务选择器各自缓存当前环境的候选。
  return [adminKeys.envSettings(env), [env, 'config', 'settings'], [env, 'candidates', field]]
}

export function EnvTargetsSection({ envId, scope }: SectionProps) {
  const perms = usePermissions(envId)
  const canWrite = perms.has('env.settings:write') || perms.has('system.environment:write')
  const settings = useEnvSettings(envId, scope)
  const [drawer, setDrawer] = useState<{ open: boolean; editing: EnvTarget | null }>({
    open: false,
    editing: null,
  })

  const columns: Column<EnvTarget>[] = [
    {
      key: 'name',
      title: T.cols.name,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
    },
    { key: 'slug', title: T.cols.slug, width: 180, render: (_, r) => <Mono>{r.slug}</Mono> },
    { key: 'rev', title: T.cols.revision, width: 96, render: (_, r) => `V${r.revision}` },
    {
      key: 'ops',
      title: T.cols.actions,
      width: 96,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: 'edit', label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
            ]}
          />
        ) : null,
    },
  ]

  if (settings.error)
    return <ErrorState error={settings.error} onRetry={() => void settings.refetch()} />
  return (
    <>
      <DataTable<EnvTarget>
        id="admin.envTargets"
        toolbar={{
          updatedAt: settings.dataUpdatedAt || undefined,
          onRefresh: () => void settings.refetch(),
          refreshing: settings.isFetching,
          actions: canWrite && (
            <Button onClick={() => setDrawer({ open: true, editing: null })}>
              <Plus aria-hidden />
              {T.add}
            </Button>
          ),
        }}
        variant="bare"
        rowKey={(r) => r.slug}
        columns={columns}
        data={settings.data?.environments ?? []}
        query={settings}
        empty={{ title: T.emptyTitle }}
      />
      {drawer.open && (
        <TargetDrawer
          envId={envId}
          editing={drawer.editing}
          onClose={() => setDrawer({ open: false, editing: null })}
        />
      )}
    </>
  )
}

function TargetDrawer({
  envId,
  editing,
  onClose,
}: {
  envId: string
  editing: EnvTarget | null
  onClose: () => void
}) {
  const [form] = Form.useForm<{ slug: string; name: string }>()
  const save = useAction(
    (vals: { slug: string; name: string }) =>
      adminApi.settingsCommand(envId, {
        action: 'environment',
        slug: editing ? editing.slug : vals.slug.trim(),
        name: vals.name.trim(),
        protected: editing ? editing.protected : vals.slug.trim().toLowerCase() === 'production',
        revision: editing?.revision ?? 0,
      }),
    {
      invalidate: settingsKeys(envId, 'environment'),
      success: T.saved,
      form,
      errorToast: false,
      onSuccess: onClose,
    },
  )

  return (
    <FormDrawer
      open
      size={480}
      title={editing ? T.editTitle(editing.name) : T.add}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        onFinish={(values) => save.mutate(values)}
        initialValues={
          editing ? { slug: editing.slug, name: editing.name } : { slug: '', name: '' }
        }
      >
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item
          name="slug"
          label={T.slugLabel}
          rules={[{ required: true, message: T.slugRequired }]}
        >
          <Input placeholder={T.slugPlaceholder} disabled={!!editing} maxLength={64} />
        </Form.Item>
        <Form.Item
          name="name"
          label={T.nameLabel}
          rules={[{ required: true, message: T.nameRequired }]}
        >
          <Input maxLength={64} />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}

export function EnvAppsSection({ envId, scope }: SectionProps) {
  const perms = usePermissions(envId)
  const confirm = useConfirm()
  const canWrite = perms.has('env.settings:write') || perms.has('system.environment:write')
  const settings = useEnvSettings(envId, scope)
  const [drawer, setDrawer] = useState<{ open: boolean; editing: EnvApp | null }>({
    open: false,
    editing: null,
  })

  const toggleArchive = useAction(
    (app: EnvApp) =>
      adminApi.settingsCommand(envId, {
        action: 'app',
        slug: app.slug,
        name: app.name,
        description: app.description,
        archived: !app.archived,
        revision: app.revision,
      }),
    {
      invalidate: settingsKeys(envId, 'application'),
      success: AP.saved,
    },
  )

  const onArchive = (app: EnvApp) => {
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

  const columns: Column<EnvApp>[] = [
    {
      key: 'name',
      title: AP.cols.name,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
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

  if (settings.error)
    return <ErrorState error={settings.error} onRetry={() => void settings.refetch()} />
  return (
    <>
      <DataTable<EnvApp>
        id="admin.envApps"
        toolbar={{
          updatedAt: settings.dataUpdatedAt || undefined,
          onRefresh: () => void settings.refetch(),
          refreshing: settings.isFetching,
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
        data={settings.data?.applications ?? []}
        query={settings}
        empty={{ title: AP.emptyTitle }}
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
  editing: EnvApp | null
  onClose: () => void
}) {
  const [form] = Form.useForm<{ slug: string; name: string; description: string }>()
  const save = useAction(
    (vals: { slug: string; name: string; description: string }) =>
      adminApi.settingsCommand(envId, {
        action: 'app',
        slug: editing ? editing.slug : vals.slug.trim(),
        name: vals.name.trim(),
        description: vals.description.trim(),
        archived: editing?.archived ?? false,
        revision: editing?.revision ?? 0,
      }),
    {
      invalidate: settingsKeys(envId, 'application'),
      success: AP.saved,
      form,
      errorToast: false,
      onSuccess: onClose,
    },
  )

  return (
    <FormDrawer
      open
      size={480}
      title={editing ? AP.editTitle(editing.name) : AP.add}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => form.submit()}
    >
      <Form
        form={form}
        onFinish={(values) => save.mutate(values)}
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
