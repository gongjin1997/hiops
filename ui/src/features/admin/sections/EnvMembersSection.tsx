// 环境详情 · 成员分区（DESIGN.md 7.7）：管理/实施/只读三档级别、添加成员抽屉、调整级别与气泡移除确认。
import { useMemo, useState } from "react";
import { Button, Form, Input, Popconfirm, Radio, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { RowAction } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useMe, usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import type { Tone } from "@/lib/status";
import { adminApi, adminKeys, useAdminAccounts, useEnvMembers, type EnvironmentMember } from "../api";
import { normalizeEnvRole, type EnvLevelRole } from "../util";
import s from "../admin.module.css";

const M = msg.admin.env.members;
const C = msg.admin.common;

const statusTone = (st: string): Tone =>
  st === "active" ? "success" : st === "pending" ? "warning" : "neutral";

const LEVEL_OPTIONS: EnvLevelRole[] = ["admin", "operator", "viewer"];

export function EnvMembersSection({ envId }: { envId: string }) {
  const me = useMe();
  const perms = usePermissions(envId);
  const members = useEnvMembers(envId);
  const canWrite = perms.has("env.member:write") || perms.has("system.environment:write");
  const canListAccounts = perms.has("system.user:read");

  const [q, setQ] = useState("");
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<EnvironmentMember | null>(null);

  const rows = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return (members.data ?? []).filter((m) =>
      !kw || m.name.toLowerCase().includes(kw) || m.username.toLowerCase().includes(kw),
    );
  }, [members.data, q]);

  const remove = useAction((userId: string) => adminApi.removeEnvMember(envId, userId), {
    invalidate: [adminKeys.envMembers(envId)],
    success: M.removed,
  });

  const columns: Column<EnvironmentMember>[] = [
    {
      key: "name",
      title: M.cols.name,
      render: (_, r) => (
        <div className={s.nameCell}>
          <span className={s.strong}>{r.name}</span>
          <span className={s.subText}>{r.username}</span>
        </div>
      ),
    },
    {
      key: "level",
      title: M.cols.level,
      width: 120,
      render: (_, r) => <Tag outline>{C.levels[normalizeEnvRole(r.role, r.level)] ?? r.role}</Tag>,
    },
    {
      key: "status",
      title: M.cols.status,
      width: 120,
      render: (_, r) => <StatusDot tone={statusTone(r.status)}>{M.accountStatus[r.status] ?? r.status}</StatusDot>,
    },
    {
      key: "ops",
      title: M.cols.actions,
      width: canWrite ? 168 : 64,
      render: (_, r) => {
        if (!canWrite) return null;
        const isSelf = me.data?.user.id === r.id;
        return (
          <div className={s.inlineRow}>
            <RowAction disabled={isSelf} disabledReason={isSelf ? M.selfBlocked : undefined} onClick={() => setEditing(r)}>
              {M.adjustLevel}
            </RowAction>
            {isSelf ? (
              <RowAction disabled disabledReason={M.selfBlocked} danger>{C.remove}</RowAction>
            ) : (
              <Popconfirm
                title={M.removeTitle(r.name)}
                description={M.removeDesc}
                okText={C.remove}
                cancelText={C.cancel}
                okButtonProps={{ danger: true }}
                onConfirm={() => void remove.mutateAsync(r.id)}
              >
                <RowAction danger>{C.remove}</RowAction>
              </Popconfirm>
            )}
          </div>
        );
      },
    },
  ];

  return (
    <>
      <Toolbar
        search={{ value: q, onChange: setQ, placeholder: M.search }}
        updatedAt={members.dataUpdatedAt || undefined}
        onRefresh={() => void members.refetch()}
        refreshing={members.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setAdding(true)}>
              {M.add}
            </Button>
          )
        }
      />
      <DataTable<EnvironmentMember>
        inset
        rowKey={(r) => r.id}
        columns={columns}
        data={rows}
        query={members}
        empty={{ title: M.emptyTitle, description: M.emptyDesc }}
      />
      {adding && (
        <AddMemberDrawer
          envId={envId}
          canListAccounts={canListAccounts}
          existingIds={new Set((members.data ?? []).map((m) => m.id))}
          onClose={() => setAdding(false)}
        />
      )}
      {editing && (
        <AdjustLevelModal envId={envId} member={editing} onClose={() => setEditing(null)} />
      )}
    </>
  );
}

function AddMemberDrawer({
  envId,
  canListAccounts,
  existingIds,
  onClose,
}: {
  envId: string;
  canListAccounts: boolean;
  existingIds: Set<string>;
  onClose: () => void;
}) {
  const accounts = useAdminAccounts(canListAccounts);
  const [selectedUserId, setSelectedUserId] = useState<string>("");
  const [lookupInput, setLookupInput] = useState("");
  const [foundMember, setFoundMember] = useState<EnvironmentMember | null>(null);
  const [role, setRole] = useState<EnvLevelRole>("operator");

  const lookup = useAction((username: string) => adminApi.lookupEnvMember(envId, username), {
    errorToast: false,
    onSuccess: (m) => {
      setFoundMember(m);
      setSelectedUserId(m.id);
    },
  });

  const save = useAction(() => adminApi.setEnvMember(envId, selectedUserId, role), {
    invalidate: [adminKeys.envMembers(envId)],
    success: M.added,
    errorToast: false,
    onSuccess: onClose,
  });

  const availableAccounts = useMemo(
    () =>
      (accounts.data ?? [])
        .filter((a) => a.status !== "disabled" && !existingIds.has(a.id))
        .map((a) => ({ value: a.id, label: `${a.name} (${a.username})` })),
    [accounts.data, existingIds],
  );

  return (
    <FormDrawer
      open
      size={480}
      title={M.addTitle}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => {
        if (selectedUserId) save.mutate();
      }}
    >
      <Form layout="vertical">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        {!!lookup.error && <Notice type="error">{errorText(lookup.error)}</Notice>}
        {canListAccounts ? (
          <Form.Item label={M.selectUser} required>
            <Select
              showSearch
              optionFilterProp="label"
              placeholder={M.selectUserPlaceholder}
              loading={accounts.isLoading}
              value={selectedUserId || undefined}
              onChange={(v) => setSelectedUserId(v)}
              options={availableAccounts}
            />
          </Form.Item>
        ) : (
          <Form.Item label={M.lookupLabel} required>
            <div className={s.inlineRow}>
              <Input
                value={lookupInput}
                onChange={(e) => setLookupInput(e.target.value)}
                placeholder={M.lookupPlaceholder}
                onPressEnter={() => lookupInput.trim() && lookup.mutate(lookupInput.trim())}
              />
              <Button loading={lookup.isPending} onClick={() => lookupInput.trim() && lookup.mutate(lookupInput.trim())}>
                {M.lookupBtn}
              </Button>
            </div>
            {foundMember && (
              <Notice type="success">{M.lookupFound(foundMember.name, foundMember.username)}</Notice>
            )}
          </Form.Item>
        )}
        <Form.Item label={M.levelLabel} required>
          <Radio.Group value={role} onChange={(e) => setRole(e.target.value as EnvLevelRole)}>
            {LEVEL_OPTIONS.map((lv) => (
              <div key={lv} className={s.radioItem}>
                <Radio value={lv}>
                  <span className={s.strong}>{C.levels[lv]}</span>
                  <div className={s.subText}>{C.levelHints[lv]}</div>
                </Radio>
              </div>
            ))}
          </Radio.Group>
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}

function AdjustLevelModal({
  envId,
  member,
  onClose,
}: {
  envId: string;
  member: EnvironmentMember;
  onClose: () => void;
}) {
  const [role, setRole] = useState<EnvLevelRole>(normalizeEnvRole(member.role, member.level));
  const save = useAction(() => adminApi.setEnvMember(envId, member.id, role), {
    invalidate: [adminKeys.envMembers(envId)],
    success: M.levelUpdated,
    errorToast: false,
    onSuccess: onClose,
  });

  return (
    <FormModal
      open
      width={460}
      title={M.adjustTitle(member.name)}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => save.mutate()}
    >
      {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
      <Radio.Group value={role} onChange={(e) => setRole(e.target.value as EnvLevelRole)}>
        {LEVEL_OPTIONS.map((lv) => (
          <div key={lv} className={s.radioItem}>
            <Radio value={lv}>
              <span className={s.strong}>{C.levels[lv]}</span>
              <div className={s.subText}>{C.levelHints[lv]}</div>
            </Radio>
          </div>
        ))}
      </Radio.Group>
    </FormModal>
  );
}
