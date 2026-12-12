// 执行节点 · Salt 分区（主控/Minion 归属/受管文件）与双通道巡检分区（DESIGN.md 7.15）。
import { useEffect, useState } from "react";
import { Button, Form, Input, Select, Switch } from "antd";
import { Download, Play, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardHead } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { StatRow, StatTile } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { formatTime } from "@/lib/format";
import { errorText, useAction } from "@/lib/query/action";
import {
  assetKeys,
  createSaltMaster,
  deleteSaltBinding,
  deleteSaltFile,
  deleteSaltMaster,
  runInspection,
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
import s from "../assets.module.css";

const S = msg.assets.nodes.salt;
const INS = msg.assets.nodes.inspection;

export function NodesSaltSection({ env }: { env: string }) {
  const [sub, setSub] = useState<"masters" | "bindings" | "files">("masters");
  return (
    <>
      <LocalTabs
        label={msg.assets.nodes.tabs.salt}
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
    </>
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
    { key: "st", title: M.cols.status, width: 120, render: (_, r) => <StatusDot tone={r.running === "success" ? "success" : "warning"}>{r.running || r.status}</StatusDot> },
    { key: "upd", title: M.cols.updated, width: 176, render: (_, r) => <Time value={r.updatedAt} /> },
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
      <Toolbar
        updatedAt={masters.dataUpdatedAt || undefined}
        onRefresh={() => void masters.refetch()}
        refreshing={masters.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setOpen(true)}>
              {M.add}
            </Button>
          )
        }
      />
      <DataTable<SaltMaster> inset rowKey={(r) => String(r.id)} columns={cols} data={masters.data ?? []} query={masters} empty={{ title: M.empty, description: M.emptyDesc }} />
      <FormDrawer open={open} size={480} title={M.addTitle} submitText={M.add} submitting={add.isPending} onClose={() => setOpen(false)} onSubmit={() => void form.validateFields().then((v) => add.mutate(v))}>
        <Form form={form} layout="vertical" requiredMark="optional">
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
    { key: "upd", title: B.cols.updated, width: 176, render: (_, r) => <Time value={r.updatedAt} /> },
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
      <Toolbar
        updatedAt={bindings.dataUpdatedAt || undefined}
        onRefresh={() => void bindings.refetch()}
        refreshing={bindings.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} disabled={(masters.data?.length ?? 0) === 0} onClick={() => { setEditing(null); setOpen(true); }}>
              {B.add}
            </Button>
          )
        }
      />
      <DataTable<SaltBinding> inset rowKey={(r) => r.assetId} columns={cols} data={bindings.data ?? []} query={bindings} empty={{ title: B.empty, description: B.emptyDesc }} />
      <FormDrawer open={open} size={480} title={editing ? B.editTitle : B.addTitle} submitText={msg.common.save} submitting={save.isPending} onClose={() => { setOpen(false); setEditing(null); }} onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}>
        <Form form={form} layout="vertical" requiredMark="optional">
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
      <Toolbar
        updatedAt={files.dataUpdatedAt || undefined}
        onRefresh={() => void files.refetch()}
        refreshing={files.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} disabled={(bindings.data?.length ?? 0) === 0} onClick={() => setOpen(true)}>
              {F.add}
            </Button>
          )
        }
      />
      <DataTable<SaltFileRule> inset rowKey={(r) => `${r.assetId}:${r.ruleVersion}`} columns={cols} data={files.data ?? []} query={files} empty={{ title: F.empty }} />
      <FormDrawer open={open} size={480} title={F.addTitle} submitText={msg.common.save} submitting={save.isPending} onClose={() => setOpen(false)} onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}>
        <Form form={form} layout="vertical" requiredMark="optional">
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

export function NodesInspectionSection({ env }: { env: string }) {
  const [report, setReport] = useState<InspectReport | null>(null);
  const [onlyBad, setOnlyBad] = useState(false);

  const inspect = useAction(() => runInspection(env), {
    errorToast: false,
    onSuccess: (res) => setReport(res),
  });

  const nodeRows = (report?.nodeFindings ?? []).filter((n) => !onlyBad || n.status !== "online");
  const masterRows = report?.masterFindings ?? [];

  const exportCsv = () => {
    if (!report) return;
    downloadCsv(
      INS.exportFile,
      [INS.cols.name, INS.cols.address, INS.cols.target, INS.cols.status, INS.cols.detail],
      report.nodeFindings.map((n) => [n.name, n.address, n.targetEnvironment, INS.status[n.status] ?? n.status, n.detail]),
    );
  };

  return (
    <div className={s.pad}>
      <div className={s.sectionHead}>
        <div className={s.inlineRow}>
          <Button type="primary" icon={<Play size={14} aria-hidden />} loading={inspect.isPending} onClick={() => inspect.mutate()}>
            {inspect.isPending ? INS.running : INS.start}
          </Button>
          {report && <span className={s.muted}>{INS.inspectedAt(formatTime(report.inspectedAt))}</span>}
        </div>
        {report && (
          <div className={s.inlineRow}>
            <span className={s.muted}>{INS.onlyBad}</span>
            <Switch size="small" checked={onlyBad} onChange={setOnlyBad} />
            <Button icon={<Download size={14} aria-hidden />} onClick={exportCsv}>{INS.export}</Button>
          </div>
        )}
      </div>
      <Notice type="info">{INS.intro}</Notice>
      {!!inspect.error && <Notice type="error">{errorText(inspect.error)}</Notice>}
      {!report ? (
        <EmptyState title={INS.empty} description={INS.emptyDesc} />
      ) : (
        <div className={s.stack}>
          <StatRow>
            <StatTile label={INS.stats.nodes} value={`${report.onlineNodes} / ${report.totalNodes}`} sub={INS.nodeSub(report.onlineNodes, report.totalNodes)} />
            <StatTile label={INS.stats.masters} value={report.saltMasters} />
            <StatTile label={INS.stats.bindings} value={report.saltBindings} />
            <StatTile label={INS.stats.files} value={report.managedFiles} />
          </StatRow>
          <Card>
            <CardHead title={INS.nodesTitle} line />
            <DataTable<InspectReport["nodeFindings"][number]>
              inset
              noFoot
              rowKey={(r) => r.nodeId}
              columns={[
                { key: "name", title: INS.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
                { key: "addr", title: INS.cols.address, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
                { key: "target", title: INS.cols.target, width: 120, render: (_, r) => r.targetEnvironment || msg.common.empty },
                { key: "st", title: INS.cols.status, width: 108, render: (_, r) => <StatusDot tone={r.status === "online" ? "success" : r.status === "offline" ? "error" : "neutral"}>{INS.status[r.status] ?? r.status}</StatusDot> },
                { key: "detail", title: INS.cols.detail, render: (_, r) => r.detail || msg.common.empty },
              ]}
              data={nodeRows}
              query={{ isLoading: false, isFetching: false, error: null, refetch: () => {} }}
              empty={{ title: INS.allGood }}
            />
          </Card>
          <Card>
            <CardHead title={INS.mastersTitle} line />
            <DataTable<InspectReport["masterFindings"][number]>
              inset
              noFoot
              rowKey={(r) => String(r.id)}
              columns={[
                { key: "ep", title: INS.cols.endpoint, render: (_, r) => <Mono>{r.endpoint}</Mono> },
                { key: "addr", title: INS.cols.address, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
                { key: "run", title: INS.cols.running, width: 120, render: (_, r) => <StatusDot tone={r.running === "success" ? "success" : "warning"}>{r.running || r.status}</StatusDot> },
                { key: "detail", title: INS.cols.detail, render: (_, r) => r.detail || msg.common.empty },
              ]}
              data={masterRows}
              query={{ isLoading: false, isFetching: false, error: null, refetch: () => {} }}
              empty={{ title: INS.noMasters }}
            />
          </Card>
        </div>
      )}
    </div>
  );
}
