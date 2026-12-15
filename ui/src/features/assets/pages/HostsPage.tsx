// 主机资产（DESIGN.md 7.6、5.36，P2）：左栏业务拓扑/资源分组树 + 右栏表格与蜂窝双视图、接入主机、重新归类、生命周期流转。
import { useEffect, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { App, Button, Dropdown, Form, Input, Segmented, Select, Skeleton, Switch } from "antd";
import { ChevronDown, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { AssetSidebar, useAssetTree } from "../sections/AssetSidebar";
import { ALL } from "../assetTree";
import { DataTable, NameLink, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor, type HexGroup, type HexItem } from "@/components/Hex/HexGrid";
import { ChannelTags, splitHostList } from "@/components/HostPicker/HostPicker";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState, ErrorState, ForbiddenState, NoMatchState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, envKeys, normalizeEnvClass, selectSessionEnvironment, sortEnvironments, switchEnvPath,
  useCurrentEnvironment, useEnvironments, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { HostActionModal, useHostWrite, useHostWriteAccess, type HostAction } from "../hostForms";
import M from "../hostMessages.json";
import E from "../hostEmpty.json";
import T from "../treeMessages.json";
import fieldStyle from "../hostForms.module.css";
import { enc } from "@/lib/request/client";
import {
  assetKeys,
  createHost,
  masterLevel,
  useOpenIncidents,
  type Host,
  type HostInput,
} from "../api";
import { EnrollDrawer } from "../sections/EnrollDrawer";
import { ReclassifyModal } from "../sections/ReclassifyModal";
import { downloadCsv, isValidIpAddress, lifecycleTone } from "../util";
import s from "../assets.module.css";

const A = msg.assets;
const H = A.hosts;

export function HostsPage() {
  const env = useRequiredEnvId();
  return <EnvironmentHosts key={env} env={env} />;
}

function EmptyEnvironment({ env, onRetry }: { env: string; onRetry: () => void }) {
  const trigger = useRef<HTMLButtonElement>(null);
  const environments = useEnvironments();
  const client = useQueryClient();
  const location = useLocation();
  const navigate = useNavigate();
  const { message } = App.useApp();
  // 列表查询兼容旧数组，缺少明细或总数不符时不能推断当前环境为空。
  const raw = client.getQueryData<{ items?: unknown; total?: number }>(assetKeys.hosts(env));
  if (!Array.isArray(raw) && (!Array.isArray(raw?.items) || (raw.total !== undefined && raw.total !== 0))) {
    return <ErrorState error={new Error(E.incomplete)} onRetry={onRetry} />;
  }
  const choices = environments.isSuccess ? environments.data : [];
  const current = choices.find((e) => e.id === env);
  const others = current ? sortEnvironments(choices.filter((e) => e.id !== env)) : [];
  const description = current?.name ? E.current.replace("{name}", () => current.name) : E.unnamed;
  const select = (id: string) => {
    if (!others.some((e) => e.id === id)) return;
    void selectSessionEnvironment(id).catch(() => void message.warning(msg.shell.envPanel.rememberFailed));
    void client.invalidateQueries({ queryKey: envKeys.list });
    void navigate(switchEnvPath(location.pathname, location.search, id, "assets/hosts"));
  };
  return <EmptyState title={H.emptyTitle}
    description={description + (others.length ? E.switch : current ? msg.shell.envPanel.onlyOne : "")}
    action={others.length > 0 && <Dropdown trigger={["click"]} autoFocus classNames={{ root: "hi-env-popup" }}
      menu={{
        items: others.map((e) => ({ key: e.id, label: e.name })),
        onClick: ({ key }) => select(key),
        onKeyDown: (event) => { if (event.key === "Escape") trigger.current?.focus({ preventScroll: true }); },
      }}>
      <Button ref={trigger} size="small" aria-haspopup="menu">{msg.shell.envPanel.title}<ChevronDown size={14} aria-hidden /></Button>
    </Dropdown>} />;
}

function EnvironmentHosts({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const list = useListState({ filterKeys: ["channel", "lifecycle", "region"] });

  const canWrite = useHostWriteAccess(env);
  const canEnroll = perms.has("node.agent:write");
  const isProd = normalizeEnvClass(envObj?.class) === "production";

  const state = useAssetTree(env);
  const { hosts, topology, master: masterData, filtered: scoped } = state;
  const incidents = useOpenIncidents(env);

  const [view, setView] = useState<"table" | "hex">("table");
  const [groupBy, setGroupBy] = useState<"module" | "region" | "zone" | "channel">("module");
  const [onlyBad, setOnlyBad] = useState(false);
  const [badFirst, setBadFirst] = useState(true);
  const [hiddenStates, setHiddenStates] = useState<string[]>([]);

  const [addOpen, setAddOpen] = useState(false);
  const [enrollOpen, setEnrollOpen] = useState(false);
  const [reclassifyOpen, setReclassifyOpen] = useState(false);
  const [edit, setEdit] = useState<{ host: Host; action: HostAction }>();
  useEffect(() => {
    if (!canWrite) { setAddOpen(false); setEdit(undefined); }
  }, [canWrite]);
  const latest = edit && hosts.data?.find(h => h.id === edit.host.id);
  const stale = !!edit && (!latest || latest.hostName !== edit.host.hostName || !!hosts.error
    || latest.lifecycleStatus === "retired" || (edit.action.kind !== "lifecycle" && !!latest.activeRequest));

  const regions = useMemo(
    () => (state.canRead ? masterData.data ?? [] : []).filter((m) => masterLevel(m.sourceType) === "region"),
    [masterData.data, state.canRead],
  );
  const zones = useMemo(
    () => (state.canRead ? masterData.data ?? [] : []).filter((m) => masterLevel(m.sourceType) === "zone"),
    [masterData.data, state.canRead],
  );

  const filtered = useMemo(() => {
    const terms = splitHostList(list.q.toLowerCase());
    const ch = list.filters.channel;
    const lc = list.filters.lifecycle;
    const reg = list.filters.region;
    return scoped.filter((h) => {
      if (ch && h.channelType !== ch) return false;
      if (lc && h.lifecycleStatus !== lc) return false;
      if (reg && h.regionId !== reg && h.regionName !== reg) return false;
      if (!terms.length) return true;
      return terms.some((t) => h.hostName.toLowerCase().includes(t) || h.address.includes(t));
    });
  }, [scoped, list.q, list.filters]);

  // 蜂窝图数据
  const alertCountsByNode = useMemo(() => {
    const map = new Map<string, number>();
    for (const inc of incidents.data ?? []) {
      if (inc.kind === "node") map.set(inc.sourceId, (map.get(inc.sourceId) ?? 0) + 1);
    }
    return map;
  }, [incidents.data]);

  const hexData = useMemo(() => {
    const counts: Record<string, number> = { ok: 0, warn: 0, err: 0, idle: 0 };
    const byGrp = new Map<string, HexItem[]>();
    for (const h of filtered) {
      let state = "idle";
      let why = H.whyNone;
      const alerts = h.goNodeId ? alertCountsByNode.get(h.goNodeId) ?? 0 : 0;
      if (h.lifecycleStatus === "retired") {
        state = "idle";
        why = H.whyRetired;
      } else if (h.channelType === "agent") {
        if (!h.goNodeOnline) {
          state = "err";
          why = H.whyOffline;
        } else if (alerts > 0) {
          state = "warn";
          why = H.whyWarn(alerts);
        } else {
          state = "ok";
          why = H.whyOnline;
        }
      } else if (h.channelType === "salt") {
        state = h.saltMasterId ? "ok" : "err";
        why = H.whySalt;
      }
      counts[state] = (counts[state] ?? 0) + 1;
      const key =
        groupBy === "region"
          ? h.regionName || H.noGroup
          : groupBy === "zone"
            ? h.securityZoneName || H.noGroup
            : groupBy === "channel"
              ? A.channel[h.channelType] ?? h.channelType
              : h.businessGroup || h.topologyNode || H.noGroup;
      const arr = byGrp.get(key) ?? [];
      arr.push({ id: h.id, state, name: h.hostName, ip: h.address, why });
      byGrp.set(key, arr);
    }
    const groups: HexGroup[] = [...byGrp.entries()].map(([name, items]) => ({ key: name, name, items }));
    return { counts, groups };
  }, [filtered, alertCountsByNode, groupBy]);

  const exportCsv = () => {
    downloadCsv(
      H.exportFile,
      [H.cols.name, H.cols.ip, H.cols.module, H.cols.region, H.cols.zone, H.cols.lifecycle, H.cols.channel, H.cols.os],
      filtered.map((h) => [
        h.hostName,
        h.address,
        h.businessGroup || h.topologyNode || "",
        h.regionName || "",
        h.securityZoneName || "",
        A.lifecycle[h.lifecycleStatus] ?? h.lifecycleStatus,
        A.channel[h.channelType] ?? h.channelType,
        h.osInfo || "",
      ]),
    );
  };

  const columns: Column<Host>[] = [
    {
      key: "name",
      title: H.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink>,
    },
    { key: "ip", title: H.cols.ip, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: "mod", title: H.cols.module, width: 140, render: (_, r) => r.businessGroup || r.topologyNode || msg.common.empty },
    { key: "reg", title: H.cols.region, width: 120, render: (_, r) => r.regionName || msg.common.empty },
    { key: "zone", title: H.cols.zone, width: 120, render: (_, r) => r.securityZoneName || msg.common.empty },
    {
      key: "lc",
      title: H.cols.lifecycle,
      width: 104,
      render: (_, r) => <StatusDot tone={lifecycleTone(r.lifecycleStatus)}>{A.lifecycle[r.lifecycleStatus] ?? r.lifecycleStatus}</StatusDot>,
    },
    { key: "ch", title: H.cols.channel, width: 152, render: (_, r) => <ChannelTags host={r} /> },
    {
      key: "ops",
      title: H.cols.actions,
      width: 184,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "detail", label: H.detail, onClick: () => navigate(envHref(env, `assets/hosts/${enc(r.id)}`)) },
            canWrite && r.lifecycleStatus !== "retired" && {
              key: "use", label: H.registerUse, disabled: !!r.activeRequest, disabledReason: M.already,
              onClick: () => setEdit({ host: r, action: { kind: "use" } }),
            },
            canWrite && r.lifecycleStatus !== "active" && r.lifecycleStatus !== "retired" && {
              key: "active",
              label: H.setActive,
              onClick: () => setEdit({ host: r, action: { kind: "lifecycle", to: "active" } }),
            },
            canWrite && r.lifecycleStatus !== "maintenance" && r.lifecycleStatus !== "retired" && {
              key: "maint",
              label: H.setMaintenance,
              onClick: () => setEdit({ host: r, action: { kind: "lifecycle", to: "maintenance" } }),
            },
            canWrite && r.lifecycleStatus !== "retired" && {
              key: "retire",
              label: H.retire,
              danger: true,
              disabled: !!r.activeRequest || !envObj,
              disabledReason: envObj ? H.retireBlocked : M.readError,
              onClick: () => setEdit({
                host: r, action: { kind: "retire", production: isProd ? envObj?.name || env : undefined },
              }),
            },
          ]}
        />
      ),
    },
  ];

  function emptyState() {
    if (state.denied) return <ForbiddenState />;
    if (hosts.isError) return <ErrorState error={hosts.error} onRetry={() => void hosts.refetch()} />;
    if (state.query.isError) return <ErrorState error={state.query.error} onRetry={() => void state.query.refetch()} />;
    if (!hosts.isSuccess || hosts.isFetching || state.query.isPending) return <Skeleton active />;
    if (state.missing) return <EmptyState title={T.missing} action={<Button size="small" onClick={() => state.select(ALL)}>{H.allHosts}</Button>} />;
    if (list.filtered) return <NoMatchState title={H.noMatch} onClear={list.reset} />;
    if (state.key !== ALL) return <EmptyState title={A.topology.business.noHosts} />;
    return <EmptyEnvironment env={env} onRetry={() => void hosts.refetch()} />;
  }

  const moreMenu = [
    canEnroll ? { key: "enroll", label: H.enroll, onClick: () => setEnrollOpen(true) } : null,
    canWrite ? { key: "reclassify", label: H.reclassify, onClick: () => setReclassifyOpen(true) } : null,
    { key: "export", label: H.exportAll, onClick: exportCsv },
  ].filter(Boolean) as { key: string; label: string; onClick: () => void }[];

  return (
    <SplitCard>
      <Pane width="side">
        <AssetSidebar key={state.kind} state={state} />
      </Pane>

      <Pane className={fieldStyle.listPane}>
        <Toolbar
          search={{ value: list.q, onChange: list.setQ, placeholder: H.search }}
          filters={[
            {
              key: "channel",
              label: H.channel,
              value: list.filters.channel,
              onChange: (v) => list.setFilter("channel", v),
              options: Object.entries(A.channel).map(([value, label]) => ({ value, label })),
            },
            {
              key: "lifecycle",
              label: H.lifecycle,
              value: list.filters.lifecycle,
              onChange: (v) => list.setFilter("lifecycle", v),
              options: Object.entries(A.lifecycle).map(([value, label]) => ({ value, label })),
            },
            ...(regions.length > 0
              ? [
                  {
                    key: "region",
                    label: H.region,
                    value: list.filters.region,
                    onChange: (v: string | undefined) => list.setFilter("region", v),
                    options: regions.map((r) => ({ value: r.id, label: r.sourceName || r.code || r.id })),
                  },
                ]
              : []),
          ]}
          filtered={list.filtered}
          onReset={list.reset}
          updatedAt={hosts.dataUpdatedAt || undefined}
          onRefresh={() => {
            void hosts.refetch();
            void topology.refetch();
            if (state.canRead) void masterData.refetch();
          }}
          refreshing={hosts.isFetching || state.query.isFetching}
          tools={
            <Segmented
              size="small"
              value={view}
              onChange={(v) => setView(v as "table" | "hex")}
              options={[
                { value: "table", label: H.viewTable },
                { value: "hex", label: H.viewHex },
              ]}
            />
          }
          actions={
            <>
              <Dropdown menu={{ items: moreMenu }} trigger={["click"]}>
                <Button>
                  {H.more} <ChevronDown size={14} aria-hidden />
                </Button>
              </Dropdown>
              {canWrite && (
                <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setAddOpen(true)}>
                  {H.add}
                </Button>
              )}
            </>
          }
        />

        {filtered.length === 0 ? emptyState() : view === "table" ? (
          <DataTable<Host>
            inset
            rowKey={(r) => r.id}
            columns={columns}
            data={filtered}
            query={hosts}
            empty={{ title: H.emptyTitle }}
          />
        ) : (
          <div className={s.hexBody}>
            <div className={s.inlineRow}>
              <Select
                size="small"
                value={groupBy}
                onChange={(v) => setGroupBy(v)}
                options={Object.entries(H.groupBy).map(([value, label]) => ({ value, label }))}
              />
              <span className={s.muted}>{H.badFirst}</span>
              <Switch size="small" checked={badFirst} onChange={setBadFirst} />
              <span className={s.muted}>{H.onlyBad}</span>
              <Switch size="small" checked={onlyBad} onChange={setOnlyBad} />
            </div>
            <HexLegend
              mode="node"
              counts={hexData.counts}
              hidden={hiddenStates}
              onToggle={(st) => setHiddenStates((p) => (p.includes(st) ? p.filter((x) => x !== st) : [...p, st]))}
              labels={H.hexLabels}
            />
            <HexGrid
              mode="node"
              groups={hexData.groups}
              labels={H.hexLabels}
              hidden={hiddenStates}
              onlyBad={onlyBad}
              badFirst={badFirst}
              size={hexSizeFor(filtered.length)}
              unit={H.unit}
              badLabel={H.hexBad}
              warnLabel={H.hexWarn}
              ariaLabel={H.hexAria}
              onOpen={(it) => navigate(envHref(env, `assets/hosts/${enc(it.id)}`))}
            />
          </div>
        )}
      </Pane>

      {canWrite && addOpen && <ConfirmProvider><AddHostDrawer
        env={env}
        regions={regions.map((r) => ({ value: r.id, label: r.sourceName || r.code || r.id }))}
        zones={zones.map((z) => ({ value: z.id, label: z.sourceName || z.code || z.id }))}
        topoOptions={(topology.data ?? []).map((n) => ({ value: n.name, label: n.name }))}
        onClose={() => setAddOpen(false)}
      /></ConfirmProvider>}
      <EnrollDrawer env={env} open={enrollOpen} onClose={() => setEnrollOpen(false)} />
      <ReclassifyModal env={env} open={reclassifyOpen} onClose={() => setReclassifyOpen(false)} />
      {canWrite && edit && <ConfirmProvider key={JSON.stringify([edit.host.id, edit.action.kind])}>
        <HostActionModal env={env} host={edit.host} action={edit.action} stale={stale} onClose={() => setEdit(undefined)} />
      </ConfirmProvider>}
    </SplitCard>
  );
}

function AddHostDrawer({
  env,
  regions,
  zones,
  topoOptions,
  onClose,
}: {
  env: string;
  regions: { value: string; label: string }[];
  zones: { value: string; label: string }[];
  topoOptions: { value: string; label: string }[];
  onClose: () => void;
}) {
  const [form] = Form.useForm<HostInput>();
  const save = useHostWrite(env, form, "create", async v => {
    const hostName = v.hostName.trim();
    await createHost(env, { ...v, hostName, address: v.address.trim() });
    return H.addDone(hostName);
  }, onClose);
  return (
    <FormDrawer open size={480} title={H.addTitle} submitText={H.add} submitting={save.busy}
      onClose={save.close} onSubmit={() => form.submit()} dirty={save.dirty}
      extraFooter={save.error && <div className={fieldStyle.drawerError}>{save.error}</div>}>
      <Form {...save.formProps} layout="vertical" initialValues={{ lifecycleStatus: "active" }}>
        <Form.Item name="hostName" label={H.form.hostName} extra={save.hasError("hostName") ? undefined : M.nameHint}
          rules={[{ required: true, whitespace: true, message: H.form.required(H.form.hostName) },
            { max: 32, message: M.nameLength }, { pattern: /^[A-Za-z0-9_.-]+$/, message: M.nameError }]}>
          <Input maxLength={32} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item
          name="address"
          label={H.form.address}
          rules={[{ required: true, validator: (_, v: string) => (isValidIpAddress(v ?? "") ? Promise.resolve() : Promise.reject(new Error(H.form.invalidIp))) }]}
        >
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="lifecycleStatus" label={H.form.lifecycle}>
          <Select options={["planned", "active", "maintenance"].map((value) => ({ value, label: A.lifecycle[value] }))} />
        </Form.Item>
        <Form.Item name="regionId" label={H.form.region} extra={save.hasError("regionId") ? undefined : H.form.regionHelp}>
          <Select allowClear placeholder={H.form.none} options={regions} />
        </Form.Item>
        <Form.Item name="securityZoneId" label={H.form.zone}>
          <Select allowClear placeholder={H.form.none} options={zones} />
        </Form.Item>
        <Form.Item name="businessGroup" label={H.form.business}>
          <Select allowClear showSearch placeholder={H.form.none} options={topoOptions} />
        </Form.Item>
        <Form.Item name="description" label={H.form.description}>
          <Input.TextArea rows={3} maxLength={500} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
