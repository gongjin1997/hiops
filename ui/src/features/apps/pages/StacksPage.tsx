// 部署堆栈列表（docs/design/页面设计.md 7.5，P1）：区分应用堆栈与运行组堆栈，支持终止、重试失败步骤与再次部署。
import { useMemo } from "react";
import { useNavigate } from "react-router";
import { Button } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { formatActorName } from "@/lib/format";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { appsKeys, executeStackAction, useRunGroups, useStacks, type DeployStack } from "../api";
import { Bindings } from "../versions/Bindings";
import { deployHref } from "../versions/requests";
import L from "../versions/messages.json";
import { DataTable, NameLink, Person, RowActions, Status, Time, TIME_WIDTH, useConfirm, type Column } from "@/foundation";

const S = msg.apps.stacks;
const ST = msg.apps.status;

export function StacksPage({ tab = "app" }: { tab?: "app" | "run-groups" }) {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canExec = perms.has("deploy.stack:execute");
  const list = useListState({ filterKeys: ["status"] });

  const stacks = useStacks(env);
  const canRead = !perms.error && perms.has("deploy.template:read");
  const runGroups = useRunGroups(env, canRead && tab === "run-groups");
  const rgNameMap = useMemo(() => new Map((runGroups.data ?? []).map((g) => [g.id, g.name])), [runGroups.data]);

  const act = useAction(
    ({ id, action, confirmEnvironment }: { id: string; action: "cancel" | "retry" | "resume"; confirmEnvironment?: string }) =>
      executeStackAction(env, id, action, { confirmEnvironment }),
    {
      invalidate: [appsKeys.stacks(env)],
    },
  );

  const allStacks = useMemo(() => stacks.data ?? [], [stacks.data]);
  const appStacks = useMemo(() => allStacks.filter((x) => !x.runGroupId), [allStacks]);
  const rgStacks = useMemo(() => allStacks.filter((x) => !!x.runGroupId), [allStacks]);

  const rows = useMemo(() => {
    const src = tab === "run-groups" ? rgStacks : appStacks;
    const kw = list.q.trim().toLowerCase();
    return src.filter((r) => {
      if (list.filters.status && r.status !== list.filters.status) return false;
      if (!kw) return true;
      return r.name.toLowerCase().includes(kw) || (r.serviceName ?? "").toLowerCase().includes(kw);
    });
  }, [tab, appStacks, rgStacks, list.q, list.filters.status]);

  const cols: Column<DeployStack>[] = [
    {
      key: "name",
      title: S.cols.name,
      width: 200,
      render: (_, r) => <NameLink to={envHref(env, `apps/stacks/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    {
      key: "tpl",
      title: tab === "app" ? L.version : S.cols.template,
      width: 210,
      render: (_, r) => <Bindings env={env} stack={r} compact groupName={r.runGroupId ? (rgNameMap.get(r.runGroupId) || L.group) : undefined} />,
    },
    { key: "svc", title: S.cols.service, width: 140, defaultHidden: true, render: (_, r) => r.serviceName || msg.common.empty },
    {
      key: "status",
      title: S.cols.status,
      width: 120,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
    { key: "by", title: S.cols.creator, width: 120, defaultHidden: true, render: (_, r) => <Person name={formatActorName(r.createdBy)} /> },
    { key: "at", title: S.cols.createdAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: S.cols.actions,
      width: 220,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "detail", label: S.detail, onClick: () => navigate(envHref(env, `apps/stacks/${enc(r.id)}`)) },
            canExec && canRead && r.templateId && r.templateVersion
              ? { key: "again", label: S.deployAgain, onClick: () => navigate(deployHref(env, r.templateId ?? "", r.templateVersion ?? "")) }
              : false,
            canExec && canRead && r.templateId && !r.templateVersion
              ? { key: "choose", label: L.chooseNew, onClick: () => navigate(envHref(env,
                "apps/stacks/new?templateId=" + enc(r.templateId ?? "") + "&chooseVersion=1")) }
              : false,
            canExec && (r.status === "failed" || r.status === "cancelled")
              ? {
                  key: "retry",
                  label: S.retry,
                  onClick: () => {
                    if (prod.isProd) {
                      void confirm({
                        title: S.prodRetryTitle(r.name),
                        content: S.prodRetryBody,
                        okText: S.retry,
                        ...prod.confirmProps,
                        onOk: () => act.mutateAsync({ id: r.id, action: "retry", confirmEnvironment: prod.confirmEnvironment }),
                      });
                      return;
                    }
                    void act.mutateAsync({ id: r.id, action: "retry" });
                  },
                }
              : false,
            canExec && (r.status === "running" || r.status === "pending")
              ? {
                  key: "cancel",
                  label: S.cancel,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: S.cancelTitle(r.name),
                      content: S.cancelBody,
                      okText: S.cancel,
                      danger: true,
                      onOk: () => act.mutateAsync({ id: r.id, action: "cancel" }),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <DataTable<DeployStack>
      id="apps.stacks"
      columns={cols}
      data={rows}
      rowKey={(r) => r.id}
      query={stacks}
      empty={list.filtered ? { title: S.noMatch } : { title: S.empty, description: S.emptyDesc }}
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: S.search },
        filters: [
          {
            key: "status",
            label: S.cols.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: stacks.dataUpdatedAt,
        onRefresh: () => void stacks.refetch(),
        refreshing: stacks.isFetching,
        actions: canExec ? (
          <Button type="primary" icon={<Plus size={15} />} onClick={() => navigate(envHref(env, "apps/stacks/new"))}>
            {S.create}
          </Button>
        ) : undefined,
      }}
      panel={{ tabs: { active: tab, items: [
          { key: "app", label: S.tabs.app, to: envHref(env, "apps/stacks"), count: appStacks.length },
          { key: "run-groups", label: S.tabs.runGroups, to: envHref(env, "apps/stacks/run-groups"), count: rgStacks.length },
        ] } }}
    />
  );
}
