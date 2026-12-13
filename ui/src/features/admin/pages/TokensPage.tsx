// 访问令牌管理（DESIGN.md 7.17，P1）：平台视角查看并吊销全部访问令牌，展示用户姓名而非原始 ID。
import { useMemo } from "react";
import { Link } from "react-router";
import { Button } from "antd";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { useConfirm } from "@/components/Overlay/Confirm";
import { StatusDot } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { adminApi, adminKeys, useAdminAccounts, useAdminTokens, type AdminTokenView } from "../api";
import { computeTokenHealth, tokenHealthTone } from "../util";
import s from "../admin.module.css";

const TK = msg.admin.tokens;

export function TokensPage() {
  const perms = usePermissions(undefined);
  const confirm = useConfirm();
  const canRevoke = perms.has("system.user:write");
  const list = useListState({ filterKeys: ["status"] });

  const tokens = useAdminTokens();
  const accounts = useAdminAccounts(perms.has("system.user:read"));

  const ownerMap = useMemo(() => {
    const m = new Map<string, { name: string; username: string }>();
    for (const a of accounts.data ?? []) {
      m.set(a.id, { name: a.name, username: a.username });
    }
    return m;
  }, [accounts.data]);

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase();
    const st = list.filters.status;
    return (tokens.data?.items ?? []).filter((t) => {
      const h = computeTokenHealth(t.expiresAt, t.revokedAt);
      if (st && h !== st) return false;
      if (!kw) return true;
      const owner = ownerMap.get(t.ownerId);
      return (
        t.name.toLowerCase().includes(kw) ||
        t.tokenPrefix.toLowerCase().includes(kw) ||
        (owner?.name.toLowerCase().includes(kw) ?? false) ||
        (owner?.username.toLowerCase().includes(kw) ?? false)
      );
    });
  }, [tokens.data, list.q, list.filters.status, ownerMap]);

  const revoke = useAction((id: string) => adminApi.revokeToken(id), {
    invalidate: [adminKeys.tokens()],
    success: TK.revoked,
  });

  const columns: Column<AdminTokenView>[] = [
    { key: "name", title: TK.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    {
      key: "owner",
      title: TK.cols.owner,
      width: 168,
      render: (_, r) => {
        const owner = ownerMap.get(r.ownerId);
        if (!owner) return msg.common.empty;
        return (
          <Link to={`/console/admin/users/${enc(r.ownerId)}/tokens`} className={s.nameCell}>
            <span className={s.strong}>{owner.name}</span>
            <span className={s.subText}>{owner.username}</span>
          </Link>
        );
      },
    },
    { key: "prefix", title: TK.cols.prefix, width: 176, render: (_, r) => <Mono>{r.tokenPrefix}</Mono> },
    { key: "created", title: TK.cols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "expires", title: TK.cols.expiresAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.expiresAt} /> },
    {
      key: "lastUsed",
      title: TK.cols.lastUsed,
      width: 200,
      render: (_, r) =>
        r.lastUsedAt ? (
          <div className={s.nameCell}>
            <Time value={r.lastUsedAt} />
            {r.lastUsedIp && <span className={s.subText}>{r.lastUsedIp}</span>}
          </div>
        ) : (
          <span className={s.muted}>{TK.neverUsed}</span>
        ),
    },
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
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: TK.search }}
        filters={[
          {
            key: "status",
            label: TK.statusFilter,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: Object.entries(TK.statuses).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={tokens.dataUpdatedAt || undefined}
        onRefresh={() => void tokens.refetch()}
        refreshing={tokens.isFetching}
      />
      <DataTable<AdminTokenView>
        inset
        rowKey={(r) => r.id}
        columns={columns}
        data={rows}
        query={tokens}
        empty={
          list.filtered
            ? { title: TK.noMatch, action: <Button size="small" onClick={list.reset}>{msg.common.reset}</Button> }
            : { title: TK.emptyTitle, description: TK.emptyDesc }
        }
      />
    </PageCard>
  );
}
