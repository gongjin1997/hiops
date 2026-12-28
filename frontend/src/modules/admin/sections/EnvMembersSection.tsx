// 环境详情 · 成员分区（页面设计「环境管理」）：管理/实施/只读三档级别、添加成员抽屉、调整级别与移除确认、级别说明（P6-15）。
import { useMemo, useState, type ReactNode } from 'react'
import { hueOf } from '@/lib/kind'
import { useParams } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { useMemberAccess, useMemberRequest, type MemberAccess } from './memberAccess'
import { labelOf, statusOf } from '@/lib/status'
import { adminApi, useAdminAccounts, useEnvMembers, type EnvironmentMember } from '../api'
import { LevelGuideDrawer } from '../levels/LevelGuide'
import LG from '../levels/messages.json'
import { envRoleToLevel, normalizeEnvRole, type EnvLevelRole } from '../util'
import {
  Avatar,
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  ErrorState,
  ForbiddenState,
  Form,
  FormDrawer,
  FormModal,
  Hint,
  Input,
  Loading,
  Notice,
  Panel,
  Person,
  Radio,
  RadioGroup,
  RowActions,
  Select,
  StatusDot,
  Tag,
  toast,
  useConfirm,
} from '@/kit'

const M = msg.admin.env.members
const C = msg.admin.common

const LEVEL_OPTIONS: EnvLevelRole[] = ['admin', 'operator', 'viewer']

// 精确成员路由。平台保留详情，环境管理级只进入目标成员区。
export function MembersEntry({ platform }: { platform: ReactNode }) {
  const { id = '' } = useParams()
  const { loading, access, env } = useMemberAccess(id)
  if (loading)
    return (
      <Panel padding="none">
        <Loading />
      </Panel>
    )
  if (!access || !env)
    return (
      <Panel padding="none">
        <ForbiddenState />
      </Panel>
    )
  if (access.platform) return <>{platform}</>
  return (
    <MemberPage name={env.name}>
      <MembersScope access={access} />
    </MemberPage>
  )
}

/** 只有环境权限的成员进入的成员页：面包屑写“环境 / 成员”，页面不另放标题。 */
function MemberPage({ name, children }: { name: string; children: ReactNode }) {
  usePageCrumbs([{ label: name }, { label: msg.admin.env.sections.members }])
  return <Panel padding="none">{children}</Panel>
}

export function EnvMembersSection({ envId }: { envId: string }) {
  const { id } = useParams()
  const { access, loading } = useMemberAccess(envId)
  if (loading) return <Loading />
  if (!access || id !== envId) return <ForbiddenState />
  return <MembersScope access={access} />
}

/** 换环境、换用户或失权时连同打开的确认框一起卸载。 */
function MembersScope({ access }: { access: MemberAccess }) {
  return (
    <ConfirmProvider key={access.key}>
      <Members access={access} />
    </ConfirmProvider>
  )
}

async function saveLevel(
  access: MemberAccess,
  user: string,
  role: EnvLevelRole,
  signal: AbortSignal,
) {
  if (!user || user === access.actor) throw new Error()
  const result = await adminApi.setEnvMember(access.id, user, role, signal)
  if (result?.id !== user || result.role !== role || result.level !== envRoleToLevel(role))
    throw new Error()
  return result
}

function Members({ access }: { access: MemberAccess }) {
  const confirm = useConfirm()
  const members = useEnvMembers(access.id, access.key, access.allowed)
  const [q, setQ] = useState('')
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<EnvironmentMember | null>(null)
  const [guide, setGuide] = useState(false)

  const rows = useMemo(() => {
    const kw = q.trim().toLowerCase()
    return (members.data ?? []).filter(
      (m) => !kw || m.name.toLowerCase().includes(kw) || m.username.toLowerCase().includes(kw),
    )
  }, [members.data, q])

  function completed(label: string) {
    if (!access.allowed()) return
    setAdding(false)
    setEditing(null)
    void members.refetch()
    void toast.success(label)
  }
  const remove = useMemberRequest(
    access,
    async (userId: string, signal) => {
      if (userId === access.actor) throw new Error()
      const out = await adminApi.removeEnvMember(access.id, userId, signal)
      if (out?.ok !== true) throw new Error()
    },
    () => completed(M.removed),
  )
  if (members.isError)
    return <ErrorState error={members.error} onRetry={() => void members.refetch()} />
  if (!members.isSuccess || members.isFetching) return <Loading />
  const canWrite = access.write && !remove.busy

  async function askRemove(member: EnvironmentMember) {
    const ok = await confirm({
      title: M.removeTitle(member.name),
      content: M.removeDesc,
      okText: C.remove,
      danger: true,
    })
    if (ok) void remove.run(member.id)
  }

  const columns: Column<EnvironmentMember>[] = [
    {
      key: 'name',
      title: M.cols.name,
      render: (_, r) => (
        <span className="flex min-w-0 items-center gap-2">
          <Avatar name={r.name} size="xs" />
          <Person name={r.name} username={r.username} />
        </span>
      ),
    },
    {
      key: 'level',
      title: M.cols.level,
      width: 120,
      render: (_, r) => (
        <Tag hue={hueOf('level', normalizeEnvRole(r.role, r.level))}>
          {labelOf(C.levels, normalizeEnvRole(r.role, r.level), 'admin.envLevel')}
        </Tag>
      ),
    },
    {
      key: 'status',
      title: M.cols.status,
      width: 120,
      render: (_, r) => (
        <StatusDot tone={statusOf('account', r.status).tone}>
          {labelOf(M.accountStatus, r.status, 'admin.memberStatus')}
        </StatusDot>
      ),
    },
    {
      key: 'ops',
      title: M.cols.actions,
      width: canWrite ? 148 : 64,
      render: (_, r) => {
        if (!canWrite) return null
        const isSelf = access.actor === r.id
        return (
          <RowActions
            actions={
              isSelf
                ? [
                    {
                      key: 'level',
                      label: M.adjustLevel,
                      onClick: () => undefined,
                      disabled: true,
                      disabledReason: M.selfBlocked,
                    },
                    {
                      key: 'remove',
                      label: C.remove,
                      danger: true,
                      onClick: () => undefined,
                      disabled: true,
                      disabledReason: M.selfBlocked,
                    },
                  ]
                : [
                    { key: 'level', label: M.adjustLevel, onClick: () => setEditing(r) },
                    {
                      key: 'remove',
                      label: C.remove,
                      danger: true,
                      onClick: () => void askRemove(r),
                    },
                  ]
            }
          />
        )
      },
    },
  ]

  return (
    <>
      <DataTable<EnvironmentMember>
        id="admin.members"
        notice={remove.error && <Notice type="error">{remove.error}</Notice>}
        toolbar={{
          search: { value: q, onChange: setQ, placeholder: M.search },
          updatedAt: members.dataUpdatedAt || undefined,
          onRefresh: () => void members.refetch(),
          refreshing: members.isFetching,
          actions: (access.levels || canWrite) && (
            <>
              {access.levels && (
                <Button variant="outline" onClick={() => setGuide(true)}>
                  {LG.action}
                </Button>
              )}
              {canWrite && (
                <Button onClick={() => setAdding(true)}>
                  <Plus aria-hidden />
                  {M.add}
                </Button>
              )}
            </>
          ),
        }}
        variant="bare"
        rowKey={(r) => r.id}
        columns={columns}
        data={rows}
        query={members}
        empty={{ title: M.emptyTitle, description: M.emptyDesc }}
      />
      {guide && <LevelGuideDrawer onClose={() => setGuide(false)} />}
      {adding && (
        <AddMemberDrawer
          access={access}
          onSaved={() => completed(M.added)}
          existingIds={new Set((members.data ?? []).map((m) => m.id))}
          onClose={() => setAdding(false)}
        />
      )}
      {editing && (
        <AdjustLevelModal
          access={access}
          onSaved={() => completed(M.levelUpdated)}
          member={editing}
          onClose={() => setEditing(null)}
        />
      )}
    </>
  )
}

function AddMemberDrawer({
  access,
  onSaved,
  existingIds,
  onClose,
}: {
  access: MemberAccess
  onSaved: () => void
  existingIds: Set<string>
  onClose: () => void
}) {
  const canListAccounts = access.accounts
  const accounts = useAdminAccounts(canListAccounts)
  const [selectedUserId, setSelectedUserId] = useState<string>('')
  const [lookupInput, setLookupInput] = useState('')
  const [foundMember, setFoundMember] = useState<EnvironmentMember | null>(null)
  const [role, setRole] = useState<EnvLevelRole>('operator')

  const lookup = useMemberRequest(
    access,
    async (username: string, signal) => {
      const result = await adminApi.lookupEnvMember(access.id, username, signal)
      if (
        !result?.id ||
        result.username !== username.toLowerCase() ||
        result.id === access.actor ||
        existingIds.has(result.id)
      )
        throw new Error()
      return result
    },
    (m) => {
      setFoundMember(m)
      setSelectedUserId(m.id)
    },
    true,
  )

  const save = useMemberRequest(
    access,
    (_: void, signal) => saveLevel(access, selectedUserId, role, signal),
    onSaved,
  )
  function search() {
    if (!lookupInput.trim() || save.busy || lookup.busy) return
    setSelectedUserId('')
    setFoundMember(null)
    void lookup.run(lookupInput.trim())
  }

  const availableAccounts = useMemo(
    () =>
      (accounts.data ?? [])
        .filter((a) => a.id !== access.actor && a.status !== 'disabled' && !existingIds.has(a.id))
        .map((a) => ({ value: a.id, label: `${a.name} (${a.username})` })),
    [accounts.data, existingIds, access.actor],
  )

  return (
    <FormDrawer
      open
      dirty={!!selectedUserId || !!lookupInput || role !== 'operator'}
      size={480}
      title={M.addTitle}
      submitText={C.save}
      submitting={save.busy}
      onClose={onClose}
      onSubmit={() => {
        if (selectedUserId && !lookup.busy && !existingIds.has(selectedUserId)) void save.run()
      }}
    >
      <Form>
        {!!save.error && <Notice type="error">{save.error}</Notice>}
        {!!lookup.error && <Notice type="error">{lookup.error}</Notice>}
        {canListAccounts ? (
          <Form.Item label={M.selectUser} required>
            <Select
              disabled={save.busy}
              searchable
              placeholder={M.selectUserPlaceholder}
              loading={accounts.isLoading}
              value={selectedUserId || undefined}
              onChange={(v) => setSelectedUserId(v)}
              options={availableAccounts}
            />
          </Form.Item>
        ) : (
          <Form.Item label={M.lookupLabel} required>
            <div className="flex flex-wrap items-center gap-2">
              <Input
                value={lookupInput}
                disabled={save.busy}
                onChange={(e) => {
                  lookup.reset()
                  setSelectedUserId('')
                  setFoundMember(null)
                  setLookupInput(e.target.value)
                }}
                placeholder={M.lookupPlaceholder}
                onEnter={search}
              />
              <Button variant="outline" loading={lookup.busy} disabled={save.busy} onClick={search}>
                {M.lookupBtn}
              </Button>
            </div>
            {foundMember && (
              <Notice type="success">
                {M.lookupFound(foundMember.name, foundMember.username)}
              </Notice>
            )}
          </Form.Item>
        )}
        <Form.Item label={M.levelLabel} required>
          <LevelRadios disabled={save.busy} value={role} onChange={setRole} />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}

/** 环境级别单选：级别名称下面写它能做什么。添加成员和调整级别共用。 */
function LevelRadios({
  value,
  onChange,
  disabled,
}: {
  value: EnvLevelRole
  onChange: (role: EnvLevelRole) => void
  disabled: boolean
}) {
  return (
    <RadioGroup
      vertical
      disabled={disabled}
      value={value}
      onChange={(next) => onChange(next as EnvLevelRole)}
    >
      {LEVEL_OPTIONS.map((lv) => (
        <Radio key={lv} value={lv}>
          <span className="font-semibold">{C.levels[lv]}</span>
          <div>
            <Hint>{C.levelHints[lv]}</Hint>
          </div>
        </Radio>
      ))}
    </RadioGroup>
  )
}

function AdjustLevelModal({
  access,
  onSaved,
  member,
  onClose,
}: {
  access: MemberAccess
  onSaved: () => void
  member: EnvironmentMember
  onClose: () => void
}) {
  const [role, setRole] = useState<EnvLevelRole>(normalizeEnvRole(member.role, member.level))
  const save = useMemberRequest(
    access,
    (_: void, signal) => saveLevel(access, member.id, role, signal),
    onSaved,
  )

  return (
    <FormModal
      open
      width={520}
      title={M.adjustTitle(member.name)}
      submitText={C.save}
      submitting={save.busy}
      onClose={onClose}
      onSubmit={() => void save.run()}
    >
      {!!save.error && <Notice type="error">{save.error}</Notice>}
      <LevelRadios disabled={save.busy} value={role} onChange={setRole} />
    </FormModal>
  )
}
