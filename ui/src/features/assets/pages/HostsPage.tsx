// 主机资产（DESIGN.md 7.6、5.36，P2）：左栏业务拓扑/资源分组树 + 右栏表格与蜂窝双视图、接入主机、重新归类、生命周期流转。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { Button, Dropdown, Form, Input, Segmented, Select, Switch } from "antd";
import { ChevronDown, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { AssetSidebar, useAssetTree } from "../sections/AssetSidebar";
import { ALL } from "../assetTree";
import { DataTable, NameLink, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor, type HexGroup, type HexItem } from "@/components/Hex/HexGrid";
import { ChannelTags, splitHostList } from "@/components/HostPicker/HostPicker";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { errorText, useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  assetKeys,
  createHost,
  masterLevel,
  registerHostUse,
  setHostLifecycle,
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

function EnvironmentHosts({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const list = useListState({ filterKeys: ["channel", "lifecycle", "region"] });

  const canWrite = perms.has("cmdb.asset:write");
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
  const [lifecycleModal, setLifecycleModal] = useState<{ host: Host; to: string } | null>(null);
  const [useModal, setUseModal] = useState<Host | null>(null);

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

  const retire = useAction(
    ({ host, reason }: { host: Host; reason: string }) => setHostLifecycle(env, host.id, "retired", reason),
    {
      invalidate: [assetKeys.hosts(env)],
      success: H.lifecycleDone,
    },
  );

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
            canWrite && r.lifecycleStatus !== "retired" && { key: "use", label: H.registerUse, onClick: () => setUseModal(r) },
            canWrite && r.lifecycleStatus !== "active" && r.lifecycleStatus !== "retired" && {
              key: "active",
              label: H.setActive,
              onClick: () => setLifecycleModal({ host: r, to: "active" }),
            },
            canWrite && r.lifecycleStatus !== "maintenance" && r.lifecycleStatus !== "retired" && {
              key: "maint",
              label: H.setMaintenance,
              onClick: () => setLifecycleModal({ host: r, to: "maintenance" }),
            },
            canWrite && r.lifecycleStatus !== "retired" && {
              key: "retire",
              label: H.retire,
              danger: true,
              disabled: !!r.activeRequest,
              disabledReason: H.retireBlocked,
              onClick: () =>
                void confirm({
                  title: H.retireTitle(r.hostName),
                  content: H.retireBody,
                  okText: H.retireOk,
                  danger: true,
                  typeToConfirm: isProd ? r.hostName : undefined,
                  onOk: () => retire.mutateAsync({ host: r, reason: H.retireOk }),
                }),
            },
          ]}
        />
      ),
    },
  ];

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

      <Pane>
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

        {view === "table" ? (
          <DataTable<Host>
            inset
            rowKey={(r) => r.id}
            columns={columns}
            data={filtered}
            query={hosts}
            empty={
              state.key !== ALL && !list.filtered ? { title: A.topology.business.noHosts } : list.filtered
                ? { title: H.noMatch, action: <Button size="small" onClick={list.reset}>{msg.common.reset}</Button> }
                : { title: H.emptyTitle, description: H.emptyDesc }
            }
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
            {filtered.length === 0 ? (
              <EmptyState title={list.filtered ? H.noMatch : state.key !== ALL ? A.topology.business.noHosts : H.emptyTitle} description={list.filtered || state.key !== ALL ? undefined : H.emptyDesc} />
            ) : (
              <>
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
              </>
            )}
          </div>
        )}
      </Pane>

      <AddHostDrawer
        env={env}
        open={addOpen}
        regions={regions.map((r) => ({ value: r.id, label: r.sourceName || r.code || r.id }))}
        zones={zones.map((z) => ({ value: z.id, label: z.sourceName || z.code || z.id }))}
        topoOptions={(topology.data ?? []).map((n) => ({ value: n.name, label: n.name }))}
        onClose={() => setAddOpen(false)}
      />
      <EnrollDrawer env={env} open={enrollOpen} onClose={() => setEnrollOpen(false)} />
      <ReclassifyModal env={env} open={reclassifyOpen} onClose={() => setReclassifyOpen(false)} />
      {lifecycleModal && (
        <LifecycleModal env={env} host={lifecycleModal.host} to={lifecycleModal.to} onClose={() => setLifecycleModal(null)} />
      )}
      {useModal && <RegisterUseModal env={env} host={useModal} onClose={() => setUseModal(null)} />}
    </SplitCard>
  );
}

function AddHostDrawer({
  env,
  open,
  regions,
  zones,
  topoOptions,
  onClose,
}: {
  env: string;
  open: boolean;
  regions: { value: string; label: string }[];
  zones: { value: string; label: string }[];
  topoOptions: { value: string; label: string }[];
  onClose: () => void;
}) {
  const [form] = Form.useForm<HostInput>();
  const save = useAction((v: HostInput) => createHost(env, { ...v, hostName: v.hostName.trim(), address: v.address.trim() }), {
    invalidate: [assetKeys.hosts(env)],
    success: (res) => H.addDone(res.hostName),
    errorToast: false,
    onSuccess: () => {
      form.resetFields();
      onClose();
    },
  });

  return (
    <FormDrawer
      open={open}
      size={480}
      title={H.addTitle}
      submitText={H.add}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}
    >
      <Form form={form} layout="vertical" initialValues={{ lifecycleStatus: "active" }}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="hostName" label={H.form.hostName} extra={H.form.hostNameHelp} rules={[{ required: true, message: H.form.required(H.form.hostName) }]}>
          <Input maxLength={64} />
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
        <Form.Item name="regionId" label={H.form.region} extra={H.form.regionHelp}>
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

function LifecycleModal({ env, host, to, onClose }: { env: string; host: Host; to: string; onClose: () => void }) {
  const [reason, setReason] = useState("");
  const save = useAction(() => setHostLifecycle(env, host.id, to, reason.trim()), {
    invalidate: [assetKeys.hosts(env), assetKeys.host(env, host.id)],
    success: H.lifecycleDone,
    errorToast: false,
    onSuccess: onClose,
  });
  return (
    <FormModal
      open
      width={460}
      title={H.lifecycleTitle(host.hostName, A.lifecycle[to] ?? to)}
      submitText={H.lifecycleOk}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => {
        if (reason.trim()) save.mutate();
      }}
    >
      <Form layout="vertical">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item label={H.reason} required>
          <Input.TextArea rows={3} value={reason} onChange={(e) => setReason(e.target.value)} placeholder={H.reasonPlaceholder} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}

function RegisterUseModal({ env, host, onClose }: { env: string; host: Host; onClose: () => void }) {
  const U = A.hostDetail.usage;
  const [purpose, setPurpose] = useState("");
  const save = useAction(() => registerHostUse(env, host.id, purpose.trim()), {
    invalidate: [assetKeys.hosts(env), assetKeys.hostRequests(env, host.id)],
    success: U.registered,
    errorToast: false,
    onSuccess: onClose,
  });
  return (
    <FormModal
      open
      width={460}
      title={U.registerTitle}
      submitText={U.register}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => {
        if (purpose.trim()) save.mutate();
      }}
    >
      <Form layout="vertical">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item label={U.purposeLabel} required>
          <Input.TextArea rows={3} value={purpose} onChange={(e) => setPurpose(e.target.value)} placeholder={U.purposePlaceholder} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
