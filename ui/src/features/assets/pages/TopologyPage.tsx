// 业务拓扑（DESIGN.md 7.10，P2）：业务树、资源分组、区域规则与重新归类预览。
import { useEffect, useMemo, useState } from "react";
import { useParams } from "react-router";
import { Button, Form, Input, InputNumber, Select, Switch } from "antd";
import { Plus, RefreshCw } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { NotFound } from "@/components/Guard/Guard";
import { ChannelTags } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { errorText, useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  assetKeys,
  createTopologyNode,
  deleteRegionRule,
  deleteTopologyNode,
  masterLevel,
  saveRegionRule,
  useHosts,
  useMasterData,
  useRegionRules,
  useTopology,
  type Host,
  type MasterDataItem,
  type RegionRule,
  type TopologyNode,
} from "../api";
import { ReclassifyModal } from "../sections/ReclassifyModal";
import { splitLines } from "../util";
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
      {active === "business" && <BusinessTreeTab env={env} />}
      {active === "resource" && <ResourceTreeTab env={env} />}
      {active === "rules" && <RegionRulesTab env={env} />}
    </PageCard>
  );
}

function BusinessTreeTab({ env }: { env: string }) {
  const B = T.business;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canWrite = perms.has("cmdb.asset:write");
  const topo = useTopology(env);
  const hosts = useHosts(env);
  const [search, setSearch] = useState("");
  const [selectedId, setSelectedId] = useState<string>("");
  const [addParent, setAddParent] = useState<TopologyNode | null | undefined>(undefined);
  const [form] = Form.useForm<{ name: string; level: string; description: string }>();

  const nodes = useMemo(
    () => (topo.data ?? []).filter((n) => !search.trim() || n.name.toLowerCase().includes(search.trim().toLowerCase())),
    [topo.data, search],
  );
  const selected = (topo.data ?? []).find((n) => n.id === selectedId) ?? nodes[0] ?? null;

  const nodeHosts = useMemo(() => {
    if (!selected) return [];
    return (hosts.data ?? []).filter(
      (h) => h.topologyNode === selected.name || h.businessGroup === selected.name || (selected.hostIds ?? []).includes(h.id),
    );
  }, [hosts.data, selected]);

  const create = useAction(
    (v: { name: string; level: string; description: string }) =>
      createTopologyNode(env, {
        name: v.name.trim(),
        level: v.level,
        description: v.description.trim(),
        parentId: addParent?.id,
      }),
    {
      invalidate: [assetKeys.topology(env)],
      success: B.added,
      errorToast: false,
      onSuccess: () => {
        form.resetFields();
        setAddParent(undefined);
      },
    },
  );

  const remove = useAction((id: string) => deleteTopologyNode(env, id), {
    invalidate: [assetKeys.topology(env)],
    success: B.removed,
    onSuccess: () => setSelectedId(""),
  });

  return (
    <SplitCard>
      <Pane width="side">
        <div className={s.treePane}>
          <div className={s.inlineRow}>
            <Input size="small" allowClear value={search} onChange={(e) => setSearch(e.target.value)} placeholder={B.search} />
            {canWrite && (
              <Button size="small" type="primary" icon={<Plus size={14} aria-hidden />} onClick={() => setAddParent(null)}>
                {B.add}
              </Button>
            )}
          </div>
          <div className={s.treeScroll}>
            {nodes.length === 0 ? (
              <EmptyState title={B.empty} description={B.emptyDesc} />
            ) : (
              nodes.map((n) => (
                <button
                  key={n.id}
                  type="button"
                  className={[s.treeNode, selected?.id === n.id ? s.treeNodeActive : ""].join(" ")}
                  onClick={() => setSelectedId(n.id)}
                >
                  <span>{n.name}</span>
                  <span className={s.treeCount}>{B.levels[n.level ?? ""] ?? n.level ?? ""}</span>
                </button>
              ))
            )}
          </div>
        </div>
      </Pane>
      <Pane>
        {!selected ? (
          <div className={s.pad}><EmptyState title={B.select} /></div>
        ) : (
          <div className={s.pad}>
            <div className={s.sectionHead}>
              <h3 className={s.sectionTitle}>{selected.name}</h3>
              {canWrite && (
                <div className={s.inlineRow}>
                  <Button size="small" onClick={() => setAddParent(selected)}>{B.addChild}</Button>
                  <Button
                    size="small"
                    danger
                    onClick={() =>
                      void confirm({
                        title: B.removeTitle(selected.name),
                        content: B.removeBody,
                        okText: B.remove,
                        danger: true,
                        onOk: () => remove.mutateAsync(selected.id),
                      })
                    }
                  >
                    {B.remove}
                  </Button>
                </div>
              )}
            </div>
            <Descriptions
              columns={3}
              items={[
                { label: B.facts.level, value: B.levels[selected.level ?? ""] ?? selected.level },
                { label: B.facts.hosts, value: B.hostCount(nodeHosts.length) },
                { label: B.description, value: selected.description },
              ]}
            />
            <DataTable<Host>
              inset
              noFoot
              rowKey={(r) => r.id}
              columns={[
                { key: "name", title: msg.assets.hosts.cols.name, render: (_, r) => <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink> },
                { key: "ip", title: msg.assets.hosts.cols.ip, width: 148, render: (_, r) => <Mono>{r.address}</Mono> },
                { key: "ch", title: msg.assets.hosts.cols.channel, width: 160, render: (_, r) => <ChannelTags host={r} /> },
              ]}
              data={nodeHosts}
              query={hosts}
              empty={{ title: B.noHosts }}
            />
          </div>
        )}
      </Pane>
      <FormDrawer
        open={addParent !== undefined}
        size={480}
        title={addParent ? B.addChildTitle(addParent.name) : B.addTitle}
        submitText={B.add}
        submitting={create.isPending}
        onClose={() => setAddParent(undefined)}
        onSubmit={() => void form.validateFields().then((v) => create.mutate(v))}
      >
        <Form form={form} layout="vertical" requiredMark="optional" initialValues={{ level: addParent ? "module" : "business", description: "" }}>
          {!!create.error && <Notice type="error">{errorText(create.error)}</Notice>}
          <Form.Item name="name" label={B.name} rules={[{ required: true }]}>
            <Input maxLength={64} />
          </Form.Item>
          <Form.Item name="level" label={B.level}>
            <Select options={Object.entries(B.levels).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          <Form.Item name="description" label={B.description}>
            <Input.TextArea rows={3} maxLength={500} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </SplitCard>
  );
}

function ResourceTreeTab({ env }: { env: string }) {
  const R = T.resource;
  const master = useMasterData(env);
  const hosts = useHosts(env);
  const [search, setSearch] = useState("");
  const [selectedId, setSelectedId] = useState("");

  const items = useMemo(
    () => (master.data ?? []).filter((m) => !search.trim() || (m.sourceName ?? "").toLowerCase().includes(search.trim().toLowerCase())),
    [master.data, search],
  );
  const selected: MasterDataItem | null = (master.data ?? []).find((m) => m.id === selectedId) ?? items[0] ?? null;

  const matchedHosts = useMemo(() => {
    if (!selected) return [];
    const name = selected.sourceName || selected.code || selected.id;
    return (hosts.data ?? []).filter(
      (h) => h.regionId === selected.id || h.securityZoneId === selected.id || h.enterpriseId === selected.id || h.regionName === name || h.securityZoneName === name,
    );
  }, [hosts.data, selected]);

  return (
    <SplitCard>
      <Pane width="side">
        <div className={s.treePane}>
          <Input size="small" allowClear value={search} onChange={(e) => setSearch(e.target.value)} placeholder={R.search} />
          <div className={s.treeScroll}>
            {items.length === 0 ? (
              <EmptyState title={R.empty} description={R.emptyDesc} />
            ) : (
              items.map((m) => (
                <button
                  key={m.id}
                  type="button"
                  className={[s.treeNode, selected?.id === m.id ? s.treeNodeActive : ""].join(" ")}
                  onClick={() => setSelectedId(m.id)}
                >
                  <span>{m.sourceName || m.code || m.id}</span>
                  <span className={s.treeCount}>{R.levels[masterLevel(m.sourceType)]}</span>
                </button>
              ))
            )}
          </div>
        </div>
      </Pane>
      <Pane>
        {!selected ? (
          <div className={s.pad}><EmptyState title={R.select} /></div>
        ) : (
          <div className={s.pad}>
            <Descriptions
              columns={3}
              items={[
                { label: T.business.name, value: selected.sourceName || selected.code },
                { label: R.code, value: <Mono>{selected.code || msg.common.empty}</Mono> },
                { label: T.business.facts.level, value: R.levels[masterLevel(selected.sourceType)] },
              ]}
            />
            <DataTable<Host>
              inset
              noFoot
              rowKey={(r) => r.id}
              columns={[
                { key: "name", title: msg.assets.hosts.cols.name, render: (_, r) => <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink> },
                { key: "ip", title: msg.assets.hosts.cols.ip, width: 148, render: (_, r) => <Mono>{r.address}</Mono> },
                { key: "ch", title: msg.assets.hosts.cols.channel, width: 160, render: (_, r) => <ChannelTags host={r} /> },
              ]}
              data={matchedHosts}
              query={hosts}
              empty={{ title: T.business.noHosts }}
            />
          </div>
        )}
      </Pane>
    </SplitCard>
  );
}

function RegionRulesTab({ env }: { env: string }) {
  const R = T.rules;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canWrite = perms.has("cmdb.asset:write");
  const rules = useRegionRules(env);
  const master = useMasterData(env);
  const topo = useTopology(env);

  const [drawer, setDrawer] = useState<{ open: boolean; editing: RegionRule | null }>({ open: false, editing: null });
  const [reclassifyOpen, setReclassifyOpen] = useState(false);

  const del = useAction((id: string) => deleteRegionRule(env, id), {
    invalidate: [assetKeys.regionRules(env)],
    success: R.removed,
  });

  const cols: Column<RegionRule>[] = [
    { key: "prio", title: R.cols.priority, width: 80, align: "right", render: (_, r) => r.priority },
    { key: "name", title: R.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    {
      key: "match",
      title: R.cols.match,
      render: (_, r) => {
        const parts: string[] = [];
        if (r.cidrs?.length) parts.push(R.matchCidr(r.cidrs.join(", ")));
        if (r.hostnamePatterns?.length) parts.push(R.matchName(r.hostnamePatterns.join(", ")));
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
    { key: "upd", title: R.cols.updated, width: 176, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: R.cols.actions,
      width: 132,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: "edit", label: R.edit, onClick: () => setDrawer({ open: true, editing: r }) },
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

  const regions = (master.data ?? []).filter((m) => masterLevel(m.sourceType) === "region").map((m) => ({ value: m.sourceName || m.code || m.id, label: m.sourceName || m.code || m.id }));
  const zones = (master.data ?? []).filter((m) => masterLevel(m.sourceType) === "zone").map((m) => ({ value: m.sourceName || m.code || m.id, label: m.sourceName || m.code || m.id }));
  const nodes = (topo.data ?? []).map((n) => ({ value: n.name, label: n.name }));

  return (
    <>
      <Toolbar
        updatedAt={rules.dataUpdatedAt || undefined}
        onRefresh={() => void rules.refetch()}
        refreshing={rules.isFetching}
        actions={
          canWrite && (
            <>
              <Button icon={<RefreshCw size={14} aria-hidden />} onClick={() => setReclassifyOpen(true)}>{R.reclassify}</Button>
              <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({ open: true, editing: null })}>{R.add}</Button>
            </>
          )
        }
      />
      <DataTable<RegionRule> inset rowKey={(r) => r.id} columns={cols} data={rules.data ?? []} query={rules} empty={{ title: R.empty, description: R.emptyDesc }} />
      <RuleDrawer env={env} open={drawer.open} editing={drawer.editing} regions={regions} zones={zones} nodes={nodes} onClose={() => setDrawer({ open: false, editing: null })} />
      <ReclassifyModal env={env} open={reclassifyOpen} onClose={() => setReclassifyOpen(false)} />
    </>
  );
}

interface RuleFormVals {
  name: string;
  priority: number;
  enabled: boolean;
  cidrsText: string;
  patternsText: string;
  targetRegion?: string;
  targetSecurityZone?: string;
  targetTopologyNode?: string;
  description?: string;
}

function RuleDrawer({
  env,
  open,
  editing,
  regions,
  zones,
  nodes,
  onClose,
}: {
  env: string;
  open: boolean;
  editing: RegionRule | null;
  regions: { value: string; label: string }[];
  zones: { value: string; label: string }[];
  nodes: { value: string; label: string }[];
  onClose: () => void;
}) {
  const R = T.rules;
  const [form] = Form.useForm<RuleFormVals>();
  useEffect(() => {
    if (!open) return;
    form.setFieldsValue(
      editing
        ? {
            name: editing.name,
            priority: editing.priority,
            enabled: editing.enabled !== false,
            cidrsText: (editing.cidrs ?? []).join("\n"),
            patternsText: (editing.hostnamePatterns ?? []).join("\n"),
            targetRegion: editing.targetRegion,
            targetSecurityZone: editing.targetSecurityZone,
            targetTopologyNode: editing.targetTopologyNode,
            description: editing.description,
          }
        : { name: "", priority: 100, enabled: true, cidrsText: "", patternsText: "", description: "" },
    );
  }, [open, editing, form]);

  const save = useAction(
    async (v: RuleFormVals) => {
      const cidrs = splitLines(v.cidrsText);
      const hostnamePatterns = splitLines(v.patternsText);
      if (!cidrs.length && !hostnamePatterns.length) throw new Error(R.needCondition);
      if (!v.targetRegion && !v.targetSecurityZone && !v.targetTopologyNode) throw new Error(R.needTarget);
      return saveRegionRule(env, editing?.id, {
        name: v.name.trim(),
        priority: v.priority ?? 100,
        enabled: v.enabled,
        cidrs,
        hostnamePatterns,
        targetRegion: v.targetRegion,
        targetSecurityZone: v.targetSecurityZone,
        targetTopologyNode: v.targetTopologyNode,
        description: (v.description ?? "").trim(),
      });
    },
    {
      invalidate: [assetKeys.regionRules(env)],
      success: R.saved,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  return (
    <FormDrawer open={open} size={480} title={editing ? R.editTitle : R.addTitle} submitText={msg.common.save} submitting={save.isPending} onClose={onClose} onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}>
      <Form form={form} layout="vertical" requiredMark="optional">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="name" label={R.name} rules={[{ required: true }]}>
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="priority" label={R.priority} extra={R.priorityHelp}>
          <InputNumber min={1} max={9999} style={{ width: "100%" }} />
        </Form.Item>
        <Form.Item name="enabled" label={R.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="cidrsText" label={R.cidrs} extra={R.cidrsHelp}>
          <Input.TextArea rows={3} />
        </Form.Item>
        <Form.Item name="patternsText" label={R.patterns} extra={R.patternsHelp}>
          <Input.TextArea rows={3} />
        </Form.Item>
        <Form.Item name="targetRegion" label={R.region}>
          <Select allowClear options={regions} />
        </Form.Item>
        <Form.Item name="targetSecurityZone" label={R.zone}>
          <Select allowClear options={zones} />
        </Form.Item>
        <Form.Item name="targetTopologyNode" label={R.node}>
          <Select allowClear showSearch options={nodes} />
        </Form.Item>
        <Form.Item name="description" label={R.description}>
          <Input.TextArea rows={2} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
