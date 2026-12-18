// 执行节点 · Salt 分区（主控/Minion 归属/受管文件）与双通道巡检分区（docs/design/页面设计.md 7.15）。
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { Button, Flex, Form, Input, Segmented, Select, Switch, Typography } from "antd";
import { Download, Play, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { HexGrid, HexLegend, hexSizeFor, type HexItem } from "@/components/Hex/HexGrid";
import { useMe, useNavigation, usePermissions } from "@/lib/auth";
import { formatTime } from "@/lib/format";
import { errorText, useAction } from "@/lib/query/action";
import { statusOf } from "@/lib/status";
import {
  assetKeys,
  createSaltMaster,
  deleteSaltBinding,
  deleteSaltFile,
  deleteSaltMaster,
  saveSaltBinding,
  saveSaltFile,
  useHosts,
  useSaltBindings,
  useSaltFiles,
  useSaltMasters,
  type InspectReport,
  type SaltBinding,
  type SaltFileRule,
  type SaltMaster,
} from "../api";
import { downloadCsv, isValidIpAddress, isValidSha256 } from "../util";
import { canInspect, masterLimit, nodeLimit, useInspection } from "./inspection";
import I from "./inspection.json";
import { HostInspection } from "../inspection/HostInspection";
import H from "../inspection/messages.json";
import s from "../assets.module.css";
import { DataTable, DescriptionList, EmptyState, ForbiddenState, FormDrawer, Mono, NameLink, Notice, Panel, RowActions, StatRow, StatTile, Status, StatusDot, SubTabs, Time, TIME_WIDTH, useConfirm, type Column } from "@/foundation";

const S = msg.assets.nodes.salt;
const INS = msg.assets.nodes.inspection;

function inspectNodeStatus(status: string) {
  const known = Object.hasOwn(INS.status, status);
  return {
    tone: statusOf("agent", known ? status : undefined).tone,
    label: known ? INS.status[status]! : I.unknown,
  };
}

export function NodesSaltSection({ env }: { env: string }) {
  const [sub, setSub] = useState<"masters" | "bindings" | "files">("masters");
  return (
    <div className={s.saltBody}>
      <SubTabs
        aria-label={msg.assets.nodes.tabs.salt}
        active={sub}
        onChange={(k) => setSub(k as "masters" | "bindings" | "files")}
        items={[
          { key: "masters", label: S.tabs.masters },
          { key: "bindings", label: S.tabs.bindings },
          { key: "files", label: S.tabs.files },
        ]}
      />
      {sub === "masters" && <SaltMastersTab env={env} />}
      {sub === "bindings" && <SaltBindingsTab env={env} />}
      {sub === "files" && <SaltFilesTab env={env} />}
    </div>
  );
}

function SaltMastersTab({ env }: { env: string }) {
  const M = S.masters;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canWrite = perms.has("node.agent:write") || perms.has("cmdb.asset:write");
  const masters = useSaltMasters(env);
  const [open, setOpen] = useState(false);
  const [form] = Form.useForm<{ endpoint: string; address: string; username: string; password: string }>();

  const add = useAction((v: { endpoint: string; address: string; username: string; password: string }) => createSaltMaster(env, v), {
    invalidate: [assetKeys.saltMasters(env)],
    success: M.added,
    form,
    errorToast: false,
    onSuccess: () => {
      form.resetFields();
      setOpen(false);
    },
  });

  const del = useAction((id: number) => deleteSaltMaster(env, id), {
    invalidate: [assetKeys.saltMasters(env), assetKeys.saltBindings(env)],
    success: M.removed,
  });

  const cols: Column<SaltMaster>[] = [
    { key: "ep", title: M.cols.endpoint, render: (_, r) => <Mono>{r.endpoint}</Mono> },
    { key: "addr", title: M.cols.address, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: "user", title: M.cols.user, width: 120, render: (_, r) => r.username },
    { key: "st", title: M.cols.status, width: 120, render: (_, r) => <Status domain="saltMaster" value={r.running || r.status} /> },
    { key: "upd", title: M.cols.updated, width: TIME_WIDTH, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: M.cols.actions,
      width: 96,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              {
                key: "del",
                label: M.remove,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: M.removeTitle(r.endpoint),
                    content: M.removeBody,
                    okText: M.remove,
                    danger: true,
                    onOk: () => del.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <DataTable<SaltMaster>
        id="assets.saltMasters"
        toolbar={{
          updatedAt: masters.dataUpdatedAt || undefined,
          onRefresh: () => void masters.refetch(),
          refreshing: masters.isFetching,
          actions: canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setOpen(true)}>
              {M.add}
            </Button>
          ),
        }} variant="bare" rowKey={(r) => String(r.id)} columns={cols} data={masters.data ?? []} query={masters} empty={{ title: M.empty, description: M.emptyDesc }} />
      <FormDrawer open={open} size={480} title={M.addTitle} submitText={M.add} submitting={add.isPending} onClose={() => setOpen(false)} onSubmit={() => void form.validateFields().then((v) => add.mutate(v))}>
        <Form form={form} layout="vertical">
          {!!add.error && <Notice type="error">{errorText(add.error)}</Notice>}
          <Form.Item name="endpoint" label={M.endpoint} extra={M.endpointHelp} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="address" label={M.address} rules={[{ required: true, validator: (_, v: string) => (isValidIpAddress(v ?? "") ? Promise.resolve() : Promise.reject(new Error(msg.assets.hosts.form.invalidIp))) }]}>
            <Input />
          </Form.Item>
          <Form.Item name="username" label={M.username} rules={[{ required: true }]}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item name="password" label={M.password} extra={M.passwordHelp} rules={[{ required: true }]}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  );
}

function SaltBindingsTab({ env }: { env: string }) {
  const B = S.bindings;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canWrite = perms.has("node.agent:write") || perms.has("cmdb.asset:write");
  const bindings = useSaltBindings(env);
  const masters = useSaltMasters(env);
  const hosts = useHosts(env);
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<SaltBinding | null>(null);
  const [form] = Form.useForm<{ assetId: string; masterId: number; minionId: string }>();

  useEffect(() => {
    if (!open) return;
    form.setFieldsValue(editing ? { assetId: editing.assetId, masterId: editing.masterId, minionId: editing.minionId } : { assetId: "", masterId: masters.data?.[0]?.id, minionId: "" });
  }, [open, editing, form, masters.data]);

  const save = useAction(
    (v: { assetId: string; masterId: number; minionId: string }) => {
      const host = (hosts.data ?? []).find((h) => h.id === v.assetId);
      return saveSaltBinding(env, {
        assetId: v.assetId,
        hostName: host?.hostName ?? editing?.hostName ?? v.assetId,
        hostIp: host?.address ?? editing?.hostIp ?? "",
        masterId: v.masterId,
        minionId: v.minionId.trim(),
      });
    },
    {
      invalidate: [assetKeys.saltBindings(env), assetKeys.hosts(env)],
      success: B.saved,
      form,
      errorToast: false,
      onSuccess: () => {
        setOpen(false);
        setEditing(null);
      },
    },
  );

  const del = useAction((assetId: string) => deleteSaltBinding(env, assetId), {
    invalidate: [assetKeys.saltBindings(env), assetKeys.hosts(env)],
    success: B.removed,
  });

  const cols: Column<SaltBinding>[] = [
    { key: "host", title: B.cols.host, render: (_, r) => <span className={s.strong}>{r.hostName}</span> },
    { key: "ip", title: B.cols.ip, width: 140, render: (_, r) => <Mono>{r.hostIp}</Mono> },
    { key: "master", title: B.cols.master, width: 140, render: (_, r) => <Mono>{r.masterIp}</Mono> },
    { key: "minion", title: B.cols.minion, render: (_, r) => <Mono>{r.minionId}</Mono> },
    { key: "upd", title: B.cols.updated, width: TIME_WIDTH, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: B.cols.actions,
      width: 132,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: "edit", label: B.edit, onClick: () => { setEditing(r); setOpen(true); } },
              {
                key: "del",
                label: B.remove,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: B.removeTitle(r.hostName),
                    content: B.removeBody,
                    okText: B.remove,
                    danger: true,
                    onOk: () => del.mutateAsync(r.assetId),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <DataTable<SaltBinding>
        id="assets.saltBindings"
        toolbar={{
          updatedAt: bindings.dataUpdatedAt || undefined,
          onRefresh: () => void bindings.refetch(),
          refreshing: bindings.isFetching,
          actions: canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} disabled={(masters.data?.length ?? 0) === 0} onClick={() => { setEditing(null); setOpen(true); }}>
              {B.add}
            </Button>
          ),
        }} variant="bare" rowKey={(r) => r.assetId} columns={cols} data={bindings.data ?? []} query={bindings} empty={{ title: B.empty, description: B.emptyDesc }} />
      <FormDrawer open={open} size={480} title={editing ? B.editTitle : B.addTitle} submitText={msg.common.save} submitting={save.isPending} onClose={() => { setOpen(false); setEditing(null); }} onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}>
        <Form form={form} layout="vertical">
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="assetId" label={B.host} rules={[{ required: true }]}>
            <Select showSearch optionFilterProp="label" disabled={!!editing} options={(hosts.data ?? []).filter((h) => h.lifecycleStatus !== "retired").map((h) => ({ value: h.id, label: `${h.hostName} (${h.address})` }))} />
          </Form.Item>
          <Form.Item name="masterId" label={B.master} rules={[{ required: true }]}>
            <Select options={(masters.data ?? []).map((m) => ({ value: m.id, label: `${m.endpoint} (${m.address})` }))} />
          </Form.Item>
          <Form.Item name="minionId" label={B.minion} extra={B.minionHelp} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  );
}

function SaltFilesTab({ env }: { env: string }) {
  const F = S.files;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canWrite = perms.has("node.agent:write") || perms.has("cmdb.asset:write");
  const files = useSaltFiles(env);
  const bindings = useSaltBindings(env);
  const [open, setOpen] = useState(false);
  const [form] = Form.useForm<{ assetId: string; source: string; destination: string; sha256: string }>();

  const hostByAsset = new Map((bindings.data ?? []).map((b) => [b.assetId, b.hostName]));

  const save = useAction((v: { assetId: string; source: string; destination: string; sha256: string }) => saveSaltFile(env, v), {
    invalidate: [assetKeys.saltFiles(env)],
    success: F.saved,
    form,
    errorToast: false,
    onSuccess: () => {
      form.resetFields();
      setOpen(false);
    },
  });

  const del = useAction((r: SaltFileRule) => deleteSaltFile(env, r.assetId, r.ruleVersion), {
    invalidate: [assetKeys.saltFiles(env)],
    success: F.removed,
  });

  const cols: Column<SaltFileRule>[] = [
    { key: "host", title: F.cols.host, width: 148, render: (_, r) => <span className={s.strong}>{hostByAsset.get(r.assetId) ?? r.assetId}</span> },
    { key: "src", title: F.cols.source, render: (_, r) => <Mono>{r.source}</Mono> },
    { key: "dst", title: F.cols.destination, render: (_, r) => <Mono>{r.destination}</Mono> },
    { key: "sha", title: F.cols.sha256, width: 132, render: (_, r) => <Mono>{r.sha256.slice(0, 12)}</Mono> },
    { key: "ver", title: F.cols.version, width: 100, render: (_, r) => r.ruleVersion },
    {
      key: "ops",
      title: F.cols.actions,
      width: 84,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              {
                key: "del",
                label: F.remove,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: F.removeTitle(r.destination),
                    content: F.removeBody,
                    okText: F.remove,
                    danger: true,
                    onOk: () => del.mutateAsync(r),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <DataTable<SaltFileRule>
        id="assets.saltFiles"
        toolbar={{
          updatedAt: files.dataUpdatedAt || undefined,
          onRefresh: () => void files.refetch(),
          refreshing: files.isFetching,
          actions: canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} disabled={(bindings.data?.length ?? 0) === 0} onClick={() => setOpen(true)}>
              {F.add}
            </Button>
          ),
        }} variant="bare" rowKey={(r) => `${r.assetId}:${r.ruleVersion}`} columns={cols} data={files.data ?? []} query={files} empty={{ title: F.empty }} />
      <FormDrawer open={open} size={480} title={F.addTitle} submitText={msg.common.save} submitting={save.isPending} onClose={() => setOpen(false)} onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}>
        <Form form={form} layout="vertical">
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="assetId" label={F.host} extra={F.hostHelp} rules={[{ required: true }]}>
            <Select showSearch optionFilterProp="label" options={(bindings.data ?? []).map((b) => ({ value: b.assetId, label: `${b.hostName} (${b.minionId})` }))} />
          </Form.Item>
          <Form.Item name="source" label={F.source} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item
            name="destination"
            label={F.destination}
            extra={F.pathHelp}
            rules={[{ required: true, validator: (_, v: string) => ((v ?? "").startsWith("/opt/hiops/files/") ? Promise.resolve() : Promise.reject(new Error(F.invalidPath))) }]}
          >
            <Input placeholder="/opt/hiops/files/" />
          </Form.Item>
          <Form.Item
            name="sha256"
            label={F.sha256}
            extra={F.sha256Help}
            rules={[{ required: true, validator: (_, v: string) => (isValidSha256(v ?? "") ? Promise.resolve() : Promise.reject(new Error(F.invalidSha))) }]}
          >
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>
    </>
  );
}

// 视图和淡化状态可分享。选择和详情只引用当前结果中的真实标识。
export function useNodeView(ids: string[], pageSize?: number) {
  const [params, setParams] = useSearchParams();
  const [marked, setMarked] = useState<Set<string>>(new Set());
  const [detail, open] = useState("");
  const active = new Set(ids);
  const selected = new Set([...marked].filter(id => active.has(id)));
  const hidden = (params.get("hide") ?? "").split(",").filter(Boolean);
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(params);
    if (key === "view" && !value && pageSize && selected.size) {
      const page = Math.floor(ids.findIndex(id => selected.has(id)) / pageSize) + 1;
      if (page > 1) next.set("page", String(page));
      else next.delete("page");
    }
    if (value) next.set(key, value);
    else next.delete(key);
    setParams(next, { replace: true });
  };
  const available = ids.length >= 20;
  const hex = available && params.get("view") === "hex";
  const toggle = (state: string) =>
    set("hide", (hidden.includes(state) ? hidden.filter(s => s !== state) : [...hidden, state]).join(","));
  const switcher = available && (
    <Segmented size="small" value={hex ? "hex" : "table"}
      onChange={value => set("view", value === "hex" ? "hex" : "")}
      options={[{ value: "table", label: msg.assets.hosts.viewTable }, { value: "hex", label: msg.assets.hosts.viewHex }]} />
  );
  const summary = <div className={s.inlineRow}>
    <span>{msg.common.totalOf(String(ids.length), msg.assets.nodes.agents.unit)}</span>
    {!!selected.size && <>
      <span role="status">{msg.common.selected(String(selected.size), msg.assets.nodes.agents.unit)}</span>
      <Button size="small" onClick={() => setMarked(new Set())}>{msg.common.clearSelection}</Button>
    </>}
  </div>;
  const selection = {
    selected: [...selected], actions: [], unit: msg.assets.nodes.agents.unit,
    onChange: (keys: React.Key[]) => setMarked(new Set(keys.map(String))),
  };
  const grid = {
    hidden, selected, onSelect: setMarked, onOpen: (item: HexItem) => open(item.id),
    unit: msg.assets.nodes.agents.unit, hint: msg.common.hexHint, size: hexSizeFor(ids.length),
  };
  return { hex, switcher, summary, selection, grid, detail, open, toggle };
}

const inspectionLabels = { ok: msg.status.check.passed, warn: msg.status.check.warning, err: msg.status.check.failed, idle: msg.status.check.unchecked };

function inspectionState(status: string) {
  const { tone } = inspectNodeStatus(status);
  if (tone === "success") return "ok";
  if (tone === "error") return "err";
  return "idle";
}

export function NodesInspectionSection({ env }: { env: string }) {
  const nav = useNavigation(env);
  const me = useMe();
  const user = me.data?.user;
  if (nav.isLoading || nav.isFetching || me.isLoading) return <Notice>{msg.common.loading}</Notice>;
  if (me.error || nav.error || !user?.id || !canInspect(nav.data, env)) return <ForbiddenState description={I.denied} />;
  return <Inspection key={JSON.stringify([env, user.id, user.subjectType])}
    env={env} actor={user.id} subject={user.subjectType} />;
}

function Inspection({ env, actor, subject }: { env: string; actor: string; subject?: string }) {
  const [onlyBad, setOnlyBad] = useState(false);
  const inspect = useInspection(env, actor, subject);
  const [byHost, setByHost] = useState(false);
  const report = inspect.report;
  const nodeRows = (report?.nodeFindings ?? []).filter((n) => !onlyBad || n.status !== "online");
  const masterRows = report?.masterFindings ?? [];
  const view = useNodeView(nodeRows.map(row => row.nodeId));
  const detail = nodeRows.find(row => row.nodeId === view.detail);
  // 登记概况按页显示，逐台主机的应答和文件结果只在按主机巡检中显示。
  const counts: Record<string, number> = {};
  const items = nodeRows.map(row => {
    const state = inspectionState(row.status);
    counts[state] = (counts[state] ?? 0) + 1;
    return { id: row.nodeId, name: row.name, ip: row.address, state, why: row.detail };
  });

  const exportCsv = () => {
    if (!report?.nodeFindings.length || !inspect.allowed()) return;
    downloadCsv(
      INS.exportFile,
      [INS.cols.name, INS.cols.address, INS.cols.target, INS.cols.status, INS.cols.detail],
      report.nodeFindings.map((n) => [n.name, n.address, n.targetEnvironment, inspectNodeStatus(n.status).label, n.detail]),
    );
  };

  if (byHost) return <HostInspection env={env} allowed={inspect.allowed} back={() => setByHost(false)} />;
  function read(action: () => void) {
    view.open("");
    view.grid.onSelect(new Set());
    action();
  }
  const paged = report?.nodeTotal !== undefined;
  return (
    <div className={s.hexBody}>
      <div className={s.inlineRow}>
        <Button type="primary" icon={<Play size={14} aria-hidden />} disabled={inspect.pending}
          onClick={() => { if (inspect.allowed()) { read(inspect.clear); setByHost(true); } }}>{H.start}</Button>
        <span className={s.muted}>{H.hostsIntro}</span>
      </div>
      <Flex justify="space-between" align="center" gap={12} wrap>
        <Flex wrap align="center" gap={8}>
          <Typography.Text strong>{H.overview}</Typography.Text>
          <Button loading={inspect.pending} onClick={() => read(inspect.start)}>
            {inspect.pending ? INS.running : INS.start}
          </Button>
          {report && <Typography.Text type="secondary">{report.inspectedAt ? INS.inspectedAt(formatTime(report.inspectedAt)) : I.noTime}</Typography.Text>}
        </Flex>
        {!!report?.nodeFindings.length && (
          <Flex wrap align="center" gap={8}>
            <Typography.Text type="secondary">{INS.onlyBad}</Typography.Text>
            <Switch aria-label={INS.onlyBad} size="small" checked={onlyBad} onChange={setOnlyBad} />
            <Button icon={<Download size={14} aria-hidden />} onClick={exportCsv}>{paged ? H.exportPage : I.export}</Button>
          </Flex>
        )}
      </Flex>
      <Notice type="info">{I.scope}</Notice>
      {inspect.error && <Notice type="error">{inspect.error}</Notice>}
      {!report && !inspect.pending && !inspect.error && <EmptyState title={H.overviewEmpty} description={H.overviewIntro} />}
      {report && (
        <div className={s.stack}>
          {paged && <Flex justify="space-between" align="center" gap={12} wrap>
            <Typography.Text strong>{H.summaryTotal} · {H.nodeTotal} {report.nodeTotal} · {H.active} {report.onlineTotal} · {H.masterTotal} {report.masterTotal}</Typography.Text>
            <Flex wrap align="center" gap={8}>
              <Button size="small" disabled={inspect.page === 1} onClick={() => read(inspect.previous)}>{msg.common.prevPage}</Button>
              <span>{H.page} {inspect.page}</span>
              <Button size="small" disabled={!report.nextCursor} onClick={() => read(inspect.next)}>{msg.common.nextPage}</Button>
            </Flex>
          </Flex>}
          {!paged && (report.totalNodes >= nodeLimit || report.saltMasters >= masterLimit) && (
            <Notice type="warning">
              {report.totalNodes >= nodeLimit && <div>{I.nodeLimit}</div>}
              {report.saltMasters >= masterLimit && <div>{I.masterLimit}</div>}
            </Notice>
          )}
          <StatRow>
            <StatTile label={paged ? H.summaryPage : I.online} value={`${report.onlineNodes} / ${report.totalNodes}`} sub={I.nodeScope} />
            <StatTile label={paged ? H.summaryMasterPage : I.masters} value={report.saltMasters} sub={I.masterScope} />
            <StatTile label={I.bindings} value={report.saltBindings} sub={I.notProbed} />
            <StatTile label={I.files} value={report.managedFiles} sub={I.notVerified} />
          </StatRow>
          <Panel
            height="auto"
            padding="none"
            title={INS.nodesTitle}
            subtitle={msg.common.totalOf(String(nodeRows.length), msg.assets.nodes.agents.unit)}
            extra={view.switcher}
            aria-label={INS.nodesTitle}
          >
            {view.hex ? <div className="hi-pad">
              <div className={s.stack}>
                <HexLegend mode="check" counts={counts} labels={inspectionLabels} hidden={view.grid.hidden} onToggle={view.toggle} />
                <HexGrid {...view.grid} mode="check" groups={[{ key: "agent", name: msg.assets.nodes.tabs.agents, items }]}
                  labels={inspectionLabels} ariaLabel={INS.nodesTitle} />
                {view.summary}
              </div>
            </div> : <DataTable<InspectReport["nodeFindings"][number]>
              selection={view.selection}
              variant="bare"
              noFoot
              rowKey={(r) => r.nodeId}
              columns={[
                { key: "name", title: INS.cols.name, render: (_, r) => <NameLink onClick={() => view.open(r.nodeId)} pressed={view.detail === r.nodeId}>{r.name}</NameLink> },
                { key: "addr", title: INS.cols.address, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
                { key: "target", title: INS.cols.target, width: 120, render: (_, r) => r.targetEnvironment || msg.common.empty },
                {
                  key: "st",
                  title: INS.cols.status,
                  width: 108,
                  render: (_, r) => {
                    const st = inspectNodeStatus(r.status);
                    return <StatusDot tone={st.tone}>{st.label}</StatusDot>;
                  },
                },
                { key: "detail", title: INS.cols.detail, render: (_, r) => r.detail || msg.common.empty },
              ]}
              data={nodeRows}
              query={{ isLoading: false, isFetching: false, error: null, refetch: () => {} }}
              empty={{ title: report.totalNodes ? I.noProblems : I.emptyNodes }}
            />}
            <FormDrawer title={detail?.name ?? ""} size={480} open={!!detail} readOnly onClose={() => view.open("")} onSubmit={() => {}}>
              {detail && <DescriptionList columns={1} items={[
                { label: INS.cols.address, value: <Mono>{detail.address}</Mono> },
                { label: INS.cols.target, value: detail.targetEnvironment },
                {
                  label: INS.cols.status,
                  value: (() => {
                    const st = inspectNodeStatus(detail.status);
                    return <StatusDot tone={st.tone}>{st.label}</StatusDot>;
                  })(),
                },
                { label: INS.cols.detail, value: detail.detail },
              ]} />}
            </FormDrawer>
          </Panel>
          <DataTable<InspectReport["masterFindings"][number]>
            noFoot
            rowKey={(r) => String(r.id)}
            columns={[
              { key: "ep", title: INS.cols.endpoint, render: (_, r) => <Mono>{r.endpoint}</Mono> },
              { key: "addr", title: INS.cols.address, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
              { key: "run", title: INS.cols.running, width: 120, render: (_, r) => <Status domain="saltMaster" value={r.running || r.status} /> },
              { key: "detail", title: INS.cols.detail, render: (_, r) => r.detail || msg.common.empty },
            ]}
            data={masterRows}
            query={{ isLoading: false, isFetching: false, error: null, refetch: () => {} }}
            empty={{ title: I.emptyMasters }}
            panel={{ title: INS.mastersTitle, subtitle: msg.common.totalOf(String(masterRows.length), msg.assets.nodes.agents.unit), height: "auto", "aria-label": INS.mastersTitle }}
          />
        </div>
      )}
    </div>
  );
}
