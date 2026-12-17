// 用户详情（docs/design/页面设计.md 7.17，P3）：基本资料、活跃会话、访问令牌（不含已下线的用户组/服务账号/角色）。
import { useParams } from "react-router";
import { Button, Skeleton, Tag } from "antd";
import { msg } from "@/i18n";
import { useMe, usePermissions } from "@/lib/auth";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  adminApi,
  adminKeys,
  useAccountSessions,
  useAdminAccounts,
  useAdminTokens,
  type AdminAccount,
  type AdminSessionView,
  type AdminTokenView,
} from "../api";
import { AccountStatus } from "../sections/AccountStatus";
import { computeTokenHealth, tokenHealthTone } from "../util";
import s from "../admin.module.css";
import { DataTable, DescriptionList, ErrorState, Mono, NotFound, Notice, ObjectSummary, Panel, RowActions, SectionNav, SectionTitle, SplitPanel, StatusDot, Time, TIME_WIDTH, useConfirm, type Column } from "@/foundation";

const U = msg.admin.users;
const TK = msg.admin.tokens;

const SECTIONS = ["profile", "sessions", "tokens"] as const;
type UserSection = (typeof SECTIONS)[number];

export function UserDetailPage() {
  const { id = "", section = "profile" } = useParams();
  const accounts = useAdminAccounts();
  const user = (accounts.data ?? []).find((a) => a.id === id);
  const known = SECTIONS.includes(section as UserSection);
  const sec = section as UserSection;

  usePageCrumbs([
    user && { label: user.name, to: `/console/admin/users/${enc(user.id)}/profile` },
    known && { label: U.sections[sec] },
  ]);

  if (!known) return <NotFound />;
  if (accounts.isLoading) return <Panel
    padding="none"
  >
    <div className={s.section}><Skeleton active /></div>
  </Panel>;
  if (accounts.error) return <Panel
    padding="none"
  >
    <ErrorState error={accounts.error} onRetry={() => void accounts.refetch()} />
  </Panel>;
  if (!user) return <NotFound />;

  const base = `/console/admin/users/${enc(user.id)}`;

  return (
    <SplitPanel
      side={<>
        <ObjectSummary
          name={user.name}
          meta={<Mono>{user.username}</Mono>}
          facts={[
            { label: U.cols.status, value: <AccountStatus account={user} /> },
            { label: U.cols.isAdmin, value: user.isAdmin ? U.platformAdmin : U.member },
            { label: U.cols.source, value: U.sources[user.credentialType] ?? user.credentialType },
          ]}
        />
        <SectionNav
          label={U.navLabel}
          active={sec}
          groups={[
            {
              items: SECTIONS.map((k) => ({ key: k, label: U.sections[k], to: `${base}/${k}` })),
            },
          ]}
        />
      </>}
    >
      {sec === "profile" && <UserProfileSection user={user} />}
      {sec === "sessions" && <UserSessionsSection user={user} />}
      {sec === "tokens" && <UserTokensSection user={user} />}
    </SplitPanel>
  );
}

function UserProfileSection({ user }: { user: AdminAccount }) {
  const me = useMe();
  const perms = usePermissions(undefined);
  const confirm = useConfirm();
  const canWrite = perms.has("system.user:write");
  const isSelf = me.data?.user.id === user.id;

  const unlock = useAction(() => adminApi.unlockAccount(user.id), {
    invalidate: [adminKeys.accounts],
    success: U.unlocked,
  });

  const resetMfa = useAction(() => adminApi.resetAccountMfa(user.id), {
    success: U.mfaReset,
  });

  const toggle = useAction(() => adminApi.updateAccount(user.id, { enabled: user.status === "disabled" }), {
    invalidate: [adminKeys.accounts],
    success: user.status === "disabled" ? U.enabledMsg : U.disabledMsg,
  });

  return (
    <div className={s.section}>
      <SectionTitle extra={<>
        {canWrite && (
          <div className={s.inlineRow}>
            <Button onClick={() => unlock.mutate()} loading={unlock.isPending}>
              {U.unlock}
            </Button>
            <Button
              onClick={() =>
                void confirm({
                  title: U.resetMfaTitle(user.name),
                  content: U.resetMfaBody,
                  okText: U.resetMfa,
                  warning: true,
                  onOk: () => resetMfa.mutateAsync(),
                })
              }
            >
              {U.resetMfa}
            </Button>
            {!isSelf && (
              <Button
                danger={user.status !== "disabled"}
                onClick={() =>
                  void confirm({
                    title: user.status === "disabled" ? U.enableTitle(user.name) : U.disableTitle(user.name),
                    content: user.status === "disabled" ? U.enableBody : U.disableBody,
                    okText: user.status === "disabled" ? U.enable : U.disable,
                    danger: user.status !== "disabled",
                    warning: user.status === "disabled",
                    onOk: () => toggle.mutateAsync(),
                  })
                }
              >
                {user.status === "disabled" ? U.enable : U.disable}
              </Button>
            )}
          </div>
        )}
      </>}>{U.sections.profile}</SectionTitle>
      <DescriptionList
        columns={2}
        items={[
          { label: U.cols.name, value: user.name },
          { label: U.cols.username, value: <Mono>{user.username}</Mono> },
          {
            label: U.cols.status,
            value: <AccountStatus account={user} />,
          },
          { label: U.cols.source, value: <Tag variant="outlined">{U.sources[user.credentialType] ?? user.credentialType}</Tag> },
          { label: U.cols.isAdmin, value: user.isAdmin ? U.platformAdmin : U.member },
        ]}
      />
      <Notice type="info">{U.envHint}</Notice>
    </div>
  );
}

function UserSessionsSection({ user }: { user: AdminAccount }) {
  const perms = usePermissions(undefined);
  const confirm = useConfirm();
  const canWrite = perms.has("system.user:write");
  const sessions = useAccountSessions(user.id);

  const revokeOne = useAction((sid: string) => adminApi.revokeSession(user.id, sid), {
    invalidate: [adminKeys.accountSessions(user.id)],
    success: U.revokeOneDone,
  });

  const revokeAll = useAction(() => adminApi.revokeAllSessions(user.id), {
    invalidate: [adminKeys.accountSessions(user.id)],
    success: U.sessionsRevoked,
  });

  const columns: Column<AdminSessionView>[] = [
    { key: "ua", title: U.sessionCols.device, render: (_, r) => r.userAgent || msg.common.empty },
    { key: "ip", title: U.sessionCols.ip, width: 148, render: (_, r) => <Mono>{r.ipAddress || msg.common.empty}</Mono> },
    { key: "created", title: U.sessionCols.createdAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "seen", title: U.sessionCols.lastSeenAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.lastSeenAt} /> },
    { key: "exp", title: U.sessionCols.expiresAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.expiresAt} /> },
    {
      key: "ops",
      title: U.sessionCols.actions,
      width: 92,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[{ key: "revoke", label: U.revokeOne, danger: true, onClick: () => revokeOne.mutate(r.id) }]}
          />
        ) : null,
    },
  ];

  const items = sessions.data?.items ?? [];

  return (
    <>
      <DataTable<AdminSessionView>
        id="admin.userSessions"
        toolbar={{
          updatedAt: sessions.dataUpdatedAt || undefined,
          onRefresh: () => void sessions.refetch(),
          refreshing: sessions.isFetching,
          actions: canWrite && items.length > 0 && (
            <Button
              danger
              onClick={() =>
                void confirm({
                  title: U.revokeTitle(user.name),
                  content: U.revokeBody,
                  okText: U.revokeSessions,
                  danger: true,
                  onOk: () => revokeAll.mutateAsync(),
                })
              }
            >
              {U.revokeSessions}
            </Button>
          ),
        }}
        variant="inset"
        rowKey={(r) => r.id}
        columns={columns}
        data={items}
        query={sessions}
        empty={{ title: U.noSessions }}
      />
    </>
  );
}

function UserTokensSection({ user }: { user: AdminAccount }) {
  const perms = usePermissions(undefined);
  const confirm = useConfirm();
  const canRevoke = perms.has("system.user:write");
  const tokens = useAdminTokens(user.id);

  const revoke = useAction((id: string) => adminApi.revokeToken(id), {
    invalidate: [adminKeys.tokens(user.id), adminKeys.tokens()],
    success: TK.revoked,
  });

  const columns: Column<AdminTokenView>[] = [
    { key: "name", title: TK.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "prefix", title: TK.cols.prefix, width: 176, render: (_, r) => <Mono>{r.tokenPrefix}</Mono> },
    { key: "created", title: TK.cols.createdAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "expires", title: TK.cols.expiresAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.expiresAt} /> },
    {
      key: "status",
      title: TK.cols.status,
      width: 112,
      render: (_, r) => {
        const h = computeTokenHealth(r.expiresAt, r.revokedAt);
        return <StatusDot tone={tokenHealthTone(h)}>{TK.statuses[h]}</StatusDot>;
      },
    },
    {
      key: "ops",
      title: TK.cols.actions,
      width: 96,
      render: (_, r) =>
        canRevoke && !r.revokedAt ? (
          <RowActions
            actions={[
              {
                key: "revoke",
                label: TK.revoke,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: TK.revokeTitle(r.name),
                    content: TK.revokeBody,
                    okText: TK.revoke,
                    danger: true,
                    onOk: () => revoke.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <DataTable<AdminTokenView>
        id="admin.userTokens"
        toolbar={{
          updatedAt: tokens.dataUpdatedAt || undefined,
          onRefresh: () => void tokens.refetch(),
          refreshing: tokens.isFetching,
        }}
        variant="inset"
        rowKey={(r) => r.id}
        columns={columns}
        data={tokens.data?.items ?? []}
        query={tokens}
        empty={{ title: U.noTokens }}
      />
    </>
  );
}
