// 业务拓扑（DESIGN.md 7.10，P2）：业务树、资源分组、区域规则与重新归类预览。
import { useState } from "react";
import { useParams } from "react-router";
import { Button, Grid } from "antd";
import { Plus, RefreshCw } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { NotFound } from "@/components/Guard/Guard";
import { ChannelTags } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { AssetSidebar, useAssetTree } from "../sections/AssetSidebar";
import { ALL, levelName, UNASSIGNED, type TreeKind } from "../assetTree";
import M from "../treeMessages.json";
import { EmptyState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { RefreshButton, Toolbar, UpdatedAt } from "@/components/Toolbar/Toolbar";
import { useNavigation } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  assetKeys,
  deleteRegionRule,
  masterLevel,
  useMasterData,
  useRegionRules,
  useTopology,
  type Host,
  type RegionRule,
} from "../api";
import { ReclassifyModal } from "../sections/ReclassifyModal";
import { RuleDrawer } from "../region/RuleDrawer";
import { canManage, ruleDefaults, validRule } from "../region/rules";
import L from "../region/messages.json";
import s from "../assets.module.css";

const T = msg.assets.topology;
const TABS = ["business", "resource", "rules"] as const;
type TopoTab = (typeof TABS)[number];

export function TopologyPage() {
  const env = useRequiredEnvId();
  const { tab = "business" } = useParams();
  const known = TABS.includes(tab as TopoTab);
  const active = tab as TopoTab;

  usePageCrumbs([known && { label: T.tabs[active] }]);
  if (!known) return <NotFound />;

  return (
    <PageCard>
      <CardTabs
        label={msg.shell.nav["assets.topology"]}
        active={active}
        items={TABS.map((k) => ({ key: k, label: T.tabs[k], to: envHref(env, `assets/topology/${k}`) }))}
      />
      {active !== "rules" && <TreeTab key={JSON.stringify([env, active])} env={env} tab={active} />}
      {active === "rules" && <RegionRulesTab env={env} />}
    </PageCard>
  );
}

function TreeTab({ env, tab }: { env: string; tab: TreeKind }) {
  const state = useAssetTree(env, tab);
  const { hosts, tree, selected, filtered, query, key } = state;
  const B = T.business;
  const R = T.resource;
  const regular = selected && key !== ALL && key !== UNASSIGNED;
  const parent = selected?.parent && tree.byKey.get(selected.parent);
  const resource = selected?.resource;
  const empty = !tree.nodes.length && !query.isLoading && !query.isError;
  return (
    <SplitCard>
      <Pane width="side"><AssetSidebar state={state} /></Pane>
      <Pane>
        <div className={s.pad}>
          <div className={s.sectionHead}>
            <h3 className={s.sectionTitle}>{selected?.label || T.tabs[tab]}</h3>
            {!state.denied && <Button size="small" icon={<RefreshCw size={14} />} loading={query.isFetching || hosts.isFetching}
              onClick={() => { void query.refetch(); void hosts.refetch(); }}>{msg.common.refresh}</Button>}
          </div>
          {regular && <Descriptions columns={3} items={[
            { label: B.facts.level, value: levelName(selected) },
            { label: B.facts.parent, value: selected.unresolved ? M.unresolved : parent ? parent.label : B.root },
            { label: B.facts.hosts, value: B.hostCount(filtered.length) },
            { label: B.facts.children, value: String(selected.children.length) },
            ...(resource ? [{ label: R.code, value: <Mono>{resource.code || msg.common.empty}</Mono> }] : []),
            { label: B.description, value: selected.description },
          ]} />}
        </div>
        {state.denied || state.missing || (query.isError && key !== ALL) ? null :
          empty && !filtered.length && !hosts.isLoading && !hosts.isError ?
            <EmptyState title={T[tab].empty} description={T[tab].emptyDesc} /> :
            <DataTable<Host>
              inset
              rowKey={r => r.id}
              columns={[
                { key: "name", title: msg.assets.hosts.cols.name, render: (_, r) => <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink> },
                { key: "ip", title: msg.assets.hosts.cols.ip, width: 148, render: (_, r) => <Mono>{r.address}</Mono> },
                { key: "ch", title: msg.assets.hosts.cols.channel, width: 160, render: (_, r) => <ChannelTags host={r} /> },
              ]}
              data={filtered}
              query={hosts}
              empty={{ title: B.noHosts }}
            />}
      </Pane>
    </SplitCard>
  );
}

function RegionRulesTab({ env }: { env: string }) {
  const nav = useNavigation(env);
  const canWrite = !nav.error && canManage(env, nav.data);
  return <ConfirmProvider key={JSON.stringify([env, canWrite])}>
    <RuleList env={env} canWrite={canWrite} />
  </ConfirmProvider>;
}

function RuleList({ env, canWrite }: { env: string; canWrite: boolean }) {
  const R = T.rules;
  const confirm = useConfirm();
  const rules = useRegionRules(env);
  const compact = Grid.useBreakpoint().xs && canWrite;
  const refresh = () => void rules.refetch();
  const master = useMasterData(env);
  const topo = useTopology(env);

  const rows = (rules.data ?? []).filter(row => validRule(row, env));
  const [editing, setEditing] = useState<RegionRule | "new" | null>(null);
  const [reclassifyOpen, setReclassifyOpen] = useState(false);

  const del = useAction((id: string) => deleteRegionRule(env, id), {
    invalidate: [assetKeys.regionRules(env)],
    success: R.removed,
  });

  const cols: Column<RegionRule>[] = [
    { key: "name", title: R.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "prio", title: R.cols.priority, width: 80, align: "right", render: (_, r) => ruleDefaults(r)?.priority },
    {
      key: "match",
      title: R.cols.match,
      render: (_, r) => {
        const parts: string[] = [];
        if (r.cidrs?.length) parts.push(R.matchCidr(r.cidrs.join(", ")));
        if (r.hostnamePatterns?.length) parts.push(R.matchName(r.hostnamePatterns.join(", ")));
        const count = Object.keys(r.labels ?? {}).length;
        if (count) parts.push(L.labelCount.replace("{n}", String(count)));
        return parts.join(msg.common.listSep) || R.none;
      },
    },
    {
      key: "target",
      title: R.cols.target,
      render: (_, r) =>
        [r.targetRegion, r.targetSecurityZone, r.targetTopologyNode].filter(Boolean).map((x) => <Tag key={x} outline>{x}</Tag>),
    },
    {
      key: "en",
      title: R.cols.enabled,
      width: 84,
      render: (_, r) => <StatusDot tone={r.enabled !== false ? "success" : "neutral"}>{r.enabled !== false ? msg.admin.common.enabled : msg.admin.common.disabled}</StatusDot>,
    },
    { key: "upd", title: R.cols.updated, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: R.cols.actions,
      width: compact ? 112 : 132,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: "edit", label: R.edit, onClick: () => setEditing(r) },
              {
                key: "del",
                label: R.remove,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: R.removeTitle(r.name),
                    content: R.removeBody,
                    okText: R.remove,
                    danger: true,
                    onOk: () => del.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  const options = (level: "region" | "zone") => (master.data ?? [])
    .filter(m => masterLevel(m.sourceType) === level)
    .map(m => ({ value: m.sourceId || m.sourceName || m.code || m.id, label: m.sourceName || m.code || m.sourceId || m.id }));
  const nodes = (topo.data ?? []).map((n) => ({ value: n.name, label: n.name }));

  return (
    <>
      <Toolbar
        updatedAt={compact ? undefined : rules.dataUpdatedAt}
        onRefresh={compact ? undefined : refresh}
        refreshing={rules.isFetching}
        actions={
          canWrite && (
            <>
              <Button icon={<RefreshCw size={14} aria-hidden />} onClick={() => setReclassifyOpen(true)}>{R.reclassify}</Button>
              <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setEditing("new")}>{R.add}</Button>
            </>
          )
        }
      >
        {compact && <>
          <UpdatedAt at={rules.dataUpdatedAt} />
          <RefreshButton onRefresh={refresh} refreshing={rules.isFetching} />
        </>}
      </Toolbar>
      {rules.data && rows.length !== rules.data.length && <Notice type="error">{L.invalidRow}</Notice>}
      <DataTable<RegionRule> inset rowKey={(r) => r.id} columns={cols} data={rows} query={rules} empty={{ title: R.empty, description: R.emptyDesc }} />
      {canWrite && editing && <RuleDrawer env={env} editing={editing === "new" ? null : editing}
        regions={options("region")} zones={options("zone")} nodes={nodes} onClose={() => setEditing(null)} />}
      <ReclassifyModal env={env} open={reclassifyOpen} onClose={() => setReclassifyOpen(false)} />
    </>
  );
}
