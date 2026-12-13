// 主机详情（DESIGN.md 7.6、7.13，P3）：左栏对象面板 + 7 分区导航（概览、执行通道、软件与服务、进程、执行记录、使用登记、变更历史）。
import { useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button, Form, Input, Modal, Skeleton } from "antd";
import { msg } from "@/i18n";
import { PageCard, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { NotFound } from "@/components/Guard/Guard";
import { ChannelTags } from "@/components/HostPicker/HostPicker";
import { Descriptions, ObjectPanel, SectionNav } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormModal } from "@/components/Overlay/Forms";
import { OneTimeSecret } from "@/components/Overlay/OneTimeSecret";
import { ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { errorText, useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  agentStatus,
  assetKeys,
  closeHostUse,
  registerHostUse,
  rotateNode,
  submitServiceOperation,
  useAgentNodes,
  useExecutionsFor,
  useHost,
  useHostRequests,
  useHostServices,
  useObjectHistory,
  useProcesses,
  useSaltBindings,
  useServiceOperations,
  type ExecutionRecord,
  type HistoryEntry,
  type Host,
  type HostRequest,
  type InstalledService,
  type ProcessDef,
} from "../api";
import { EnrollDrawer } from "../sections/EnrollDrawer";
import { agentTone, formatMemoryBytes, lifecycleTone } from "../util";
import s from "../assets.module.css";

const A = msg.assets;
const D = A.hostDetail;
const SECTIONS = ["overview", "channels", "services", "processes", "runs", "usage", "history"] as const;
type HostSection = (typeof SECTIONS)[number];

export function HostDetailPage() {
  const env = useRequiredEnvId();
  const { id = "", section = "overview" } = useParams();
  const hostQ = useHost(env, id);
  const host = hostQ.data;
  const known = SECTIONS.includes(section as HostSection);
  const sec = section as HostSection;

  usePageCrumbs([
    host && { label: host.hostName, to: envHref(env, `assets/hosts/${enc(host.id)}/overview`) },
    known && { label: D.tabs[sec] },
  ]);

  if (!known) return <NotFound />;
  if (hostQ.isLoading) return <PageCard><div className={s.pad}><Skeleton active /></div></PageCard>;
  if (hostQ.error) return <PageCard><ErrorState error={hostQ.error} onRetry={() => void hostQ.refetch()} /></PageCard>;
  if (!host) return <NotFound />;

  const base = envHref(env, `assets/hosts/${enc(host.id)}`);

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={host.hostName}
          meta={<Mono>{host.address}</Mono>}
          facts={[
            { label: D.overview.lifecycle, value: <StatusDot tone={lifecycleTone(host.lifecycleStatus)}>{A.lifecycle[host.lifecycleStatus] ?? host.lifecycleStatus}</StatusDot> },
            { label: A.hosts.cols.channel, value: <ChannelTags host={host} /> },
            { label: D.overview.region, value: host.regionName || msg.common.empty },
          ]}
        />
        <SectionNav
          label={host.hostName}
          active={sec}
          groups={[
            { items: SECTIONS.map((k) => ({ key: k, label: D.tabs[k], to: `${base}/${k}` })) },
          ]}
        />
      </Pane>
      <Pane>
        {sec === "overview" && <OverviewTab host={host} />}
        {sec === "channels" && <ChannelsTab env={env} host={host} />}
        {sec === "services" && <ServicesTab env={env} host={host} />}
        {sec === "processes" && <ProcessesTab env={env} host={host} />}
        {sec === "runs" && <RunsTab env={env} host={host} />}
        {sec === "usage" && <UsageTab env={env} host={host} />}
        {sec === "history" && <HistoryTab env={env} host={host} />}
      </Pane>
    </SplitCard>
  );
}

function OverviewTab({ host }: { host: Host }) {
  const O = D.overview;
  return (
    <div className={s.pad}>
      {host.lifecycleStatus === "retired" && <Notice type="warning">{A.hosts.retiredNote}</Notice>}
      <Descriptions
        columns={2}
        items={[
          { label: O.ip, value: <Mono>{host.address}</Mono> },
          { label: O.lifecycle, value: <StatusDot tone={lifecycleTone(host.lifecycleStatus)}>{A.lifecycle[host.lifecycleStatus] ?? host.lifecycleStatus}</StatusDot> },
          { label: O.module, value: host.businessGroup || host.topologyNode },
          { label: O.region, value: host.regionName },
          { label: O.zone, value: host.securityZoneName },
          { label: O.os, value: host.osInfo },
          { label: O.arch, value: host.arch },
          { label: O.cpu, value: host.cpu ? O.cores(host.cpu) : undefined },
          { label: O.memory, value: formatMemoryBytes(host.memoryBytes) || undefined },
          host.retiredAt ? { label: O.retiredAt, value: <Time value={host.retiredAt} /> } : false,
          host.retireReason ? { label: O.retireReason, value: host.retireReason, span: 2 } : false,
        ]}
      />
    </div>
  );
}

function ChannelsTab({ env, host }: { env: string; host: Host }) {
  const CH = D.channels;
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canAgent = perms.has("node.agent:write");
  const nodes = useAgentNodes(env, perms.has("node.agent:read"));
  const bindings = useSaltBindings(env);
  const [enrollOpen, setEnrollOpen] = useState(false);
  const [rotated, setRotated] = useState<{ name: string; token: string } | null>(null);

  const agent = (nodes.data ?? []).find((n) => n.id === host.goNodeId || n.name === host.hostName || n.address === host.address);
  const binding = (bindings.data ?? []).find((b) => b.assetId === host.id || b.hostName === host.hostName || b.hostIp === host.address);

  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate: [assetKeys.nodes(env), assetKeys.hosts(env)],
    onSuccess: (res) => setRotated({ name: res.name, token: res.token }),
  });

  interface ChannelRow {
    key: string;
    channel: string;
    id: string;
    status: string;
    tone: "success" | "error" | "warning" | "neutral";
    seen?: string | null;
    master?: string;
    kind: "agent" | "salt";
  }

  const rows: ChannelRow[] = [
    {
      key: "agent",
      channel: CH.agent,
      id: agent?.name ?? CH.notEnrolled,
      status: agent ? agentStatus(agent) : CH.notEnrolled,
      tone: agent ? (agentTone(agentStatus(agent)) as "success" | "error" | "warning" | "neutral") : "neutral",
      seen: agent?.lastSeen,
      kind: "agent",
    },
    {
      key: "salt",
      channel: CH.salt,
      id: binding?.minionId ?? CH.notEnrolled,
      status: binding ? CH.saltStatus : CH.notEnrolled,
      tone: binding ? "success" : "neutral",
      master: binding ? CH.saltMaster(binding.masterIp) : undefined,
      kind: "salt",
    },
  ];

  const cols: Column<ChannelRow>[] = [
    { key: "ch", title: CH.cols.channel, width: 132, render: (_, r) => <span className={s.strong}>{r.channel}</span> },
    { key: "id", title: CH.cols.id, render: (_, r) => <Mono>{r.id}</Mono> },
    { key: "st", title: CH.cols.status, width: 132, render: (_, r) => <StatusDot tone={r.tone}>{r.status}</StatusDot> },
    { key: "seen", title: CH.cols.seen, width: TIME_WIDTH, keepWidth: true, render: (_, r) => (r.seen ? <Time value={r.seen} /> : msg.common.empty) },
    { key: "master", title: CH.cols.master, width: 148, render: (_, r) => r.master || msg.common.empty },
    {
      key: "ops",
      title: CH.cols.actions,
      width: 176,
      render: (_, r) => {
        if (r.kind === "agent") {
          return (
            <RowActions
              actions={[
                !agent && canAgent && { key: "enroll", label: CH.enroll, onClick: () => setEnrollOpen(true) },
                agent && canAgent && {
                  key: "rot",
                  label: CH.rotate,
                  onClick: () =>
                    void confirm({
                      title: A.nodes.agents.rotateTitle(agent.name),
                      content: A.nodes.agents.rotateBody,
                      okText: A.nodes.agents.rotateOk,
                      warning: true,
                      onOk: () => rotate.mutateAsync(agent.id),
                    }),
                },
              ]}
            />
          );
        }
        return (
          <RowActions
            actions={[{ key: "check", label: CH.checkSalt, onClick: () => navigate(envHref(env, "assets/nodes/inspection")) }]}
          />
        );
      },
    },
  ];

  return (
    <div className={s.pad}>
      <DataTable<ChannelRow>
        inset
        noFoot
        rowKey={(r) => r.key}
        columns={cols}
        data={rows}
        query={nodes}
        empty={{ title: CH.notEnrolled }}
      />
      <EnrollDrawer
        env={env}
        open={enrollOpen}
        prefill={{ name: host.hostName, address: host.address, nodeId: host.goNodeId }}
        onClose={() => setEnrollOpen(false)}
      />
      <Modal
        open={!!rotated}
        title={rotated ? A.nodes.agents.rotatedTitle(rotated.name) : ""}
        onCancel={() => setRotated(null)}
        footer={<Button type="primary" onClick={() => setRotated(null)}>{msg.common.close}</Button>}
        width={520}
      >
        {rotated && <OneTimeSecret secret={rotated.token} warning={A.nodes.agents.rotatedWarning} filename="agent-token.txt" />}
      </Modal>
    </div>
  );
}

function ServicesTab({ env, host }: { env: string; host: Host }) {
  const SV = D.services;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canOp = perms.has("node.agent:write") || perms.has("ops.command:execute");
  const servicesQ = useHostServices(env, !!host.goNodeId);

  const list = useMemo(
    () => (servicesQ.data ?? []).filter((x) => x.nodeId === host.goNodeId || x.nodeName === host.hostName),
    [servicesQ.data, host],
  );

  const runAction = useAction(
    ({ svc, action }: { svc: InstalledService; action: "start" | "stop" | "restart" | "status" }) =>
      submitServiceOperation(env, svc, action),
    {
      invalidate: [assetKeys.hostServices(env)],
      success: SV.submitted,
    },
  );

  const cols: Column<InstalledService>[] = [
    { key: "app", title: SV.cols.app, render: (_, r) => <span className={s.strong}>{r.application}</span> },
    { key: "ver", title: SV.cols.version, width: 140, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "target", title: SV.cols.target, width: 120, render: (_, r) => r.environment || msg.common.empty },
    { key: "fmt", title: SV.cols.format, width: 100, render: (_, r) => <Tag outline>{r.packageFormat}</Tag> },
    {
      key: "last",
      title: SV.cols.last,
      width: 200,
      render: (_, r) => <ServiceLastOp env={env} node={r.nodeId} app={r.application} />,
    },
    {
      key: "ops",
      title: SV.cols.actions,
      width: 210,
      render: (_, r) =>
        canOp ? (
          <RowActions
            actions={[
              { key: "status", label: SV.status, onClick: () => runAction.mutate({ svc: r, action: "status" }) },
              {
                key: "restart",
                label: SV.restart,
                onClick: () =>
                  void confirm({
                    title: SV.actionTitle(SV.restart, r.application),
                    content: SV.actionBody(host.hostName),
                    okText: SV.restart,
                    warning: true,
                    onOk: () => runAction.mutateAsync({ svc: r, action: "restart" }),
                  }),
              },
              {
                key: "start",
                label: SV.start,
                onClick: () => runAction.mutate({ svc: r, action: "start" }),
              },
              {
                key: "stop",
                label: SV.stop,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: SV.actionTitle(SV.stop, r.application),
                    content: SV.actionBody(host.hostName),
                    okText: SV.stop,
                    danger: true,
                    onOk: () => runAction.mutateAsync({ svc: r, action: "stop" }),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <DataTable<InstalledService>
      inset
      noFoot
      rowKey={(r) => `${r.nodeId}:${r.application}:${r.releaseId}`}
      columns={cols}
      data={list}
      query={servicesQ}
      empty={{ title: host.goNodeId ? SV.empty : SV.emptyNoAgent }}
    />
  );
}

function ServiceLastOp({ env, node, app }: { env: string; node: string; app: string }) {
  const ops = useServiceOperations(env, node, app, true);
  const latest = ops.data?.[0];
  if (!latest) return <span className={s.muted}>{msg.common.empty}</span>;
  const label = D.services.actions[latest.action] ?? latest.action;
  return <span>{D.services.opState(label, latest.status)}</span>;
}

function ProcessesTab({ env, host }: { env: string; host: Host }) {
  const P = D.processes;
  const procs = useProcesses(env);
  const list = useMemo(
    () => (procs.data ?? []).filter((p) => (p.hostNames ?? []).includes(host.hostName) || (p.hostNames ?? []).includes(host.id)),
    [procs.data, host],
  );
  const cols: Column<ProcessDef>[] = [
    { key: "name", title: P.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "proc", title: P.cols.process, width: 160, render: (_, r) => <Mono>{r.processName || msg.common.empty}</Mono> },
    { key: "port", title: P.cols.port, width: 96, align: "right", render: (_, r) => r.port || msg.common.empty },
    { key: "dir", title: P.cols.dir, render: (_, r) => <Mono>{r.workDir || msg.common.empty}</Mono> },
  ];
  return <DataTable<ProcessDef> inset noFoot rowKey={(r) => r.id} columns={cols} data={list} query={procs} empty={{ title: P.empty }} />;
}

function RunsTab({ env, host }: { env: string; host: Host }) {
  const R = D.runs;
  const perms = usePermissions(env);
  const runs = useExecutionsFor(env, host.hostName, perms.has("ops.record:read"));
  const cols: Column<ExecutionRecord>[] = [
    { key: "type", title: R.cols.type, width: 112, render: (_, r) => <Tag outline>{r.typeLabel || r.type}</Tag> },
    { key: "name", title: R.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "status", title: R.cols.status, width: 112, render: (_, r) => r.status },
    { key: "actor", title: R.cols.actor, width: 120, render: (_, r) => r.actor || msg.common.empty },
    { key: "time", title: R.cols.time, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.startedAt} /> },
  ];
  return (
    <div className={s.pad}>
      <Notice type="info">{R.note}</Notice>
      <DataTable<ExecutionRecord> inset noFoot rowKey={(r) => r.id} columns={cols} data={runs.data ?? []} query={runs} empty={{ title: R.empty }} />
    </div>
  );
}

function UsageTab({ env, host }: { env: string; host: Host }) {
  const U = D.usage;
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canWrite = perms.has("cmdb.asset:write");
  const reqs = useHostRequests(env, host.id);
  const [open, setOpen] = useState(false);
  const [purpose, setPurpose] = useState("");

  const active = (reqs.data ?? []).find((r) => r.state === "assigned" || r.state === "requested");

  const reg = useAction(() => registerHostUse(env, host.id, purpose.trim()), {
    invalidate: [assetKeys.hostRequests(env, host.id), assetKeys.host(env, host.id), assetKeys.hosts(env)],
    success: U.registered,
    errorToast: false,
    onSuccess: () => {
      setPurpose("");
      setOpen(false);
    },
  });

  const giveBack = useAction((req: HostRequest) => closeHostUse(env, host.id, req, U.giveBackReason), {
    invalidate: [assetKeys.hostRequests(env, host.id), assetKeys.host(env, host.id), assetKeys.hosts(env)],
    success: U.returned,
  });

  const cols: Column<HostRequest>[] = [
    { key: "user", title: U.cols.user, width: 140, render: (_, r) => r.requesterName || r.requester },
    { key: "purpose", title: U.cols.purpose, render: (_, r) => r.purpose || msg.common.empty },
    {
      key: "state",
      title: U.cols.state,
      width: 112,
      render: (_, r) => <Tag outline>{(msg.status.resourceRequest as Record<string, string>)[r.state] ?? r.state}</Tag>,
    },
    { key: "updated", title: U.cols.updated, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
  ];

  return (
    <div className={s.pad}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{U.current}</h3>
        {canWrite && host.lifecycleStatus !== "retired" && !active && (
          <Button type="primary" onClick={() => setOpen(true)}>{U.register}</Button>
        )}
        {canWrite && active && (
          <Button
            danger
            onClick={() =>
              void confirm({
                title: U.giveBackTitle(host.hostName),
                content: U.giveBackBody,
                okText: active.state === "requested" ? U.withdraw : U.giveBack,
                danger: true,
                onOk: () => giveBack.mutateAsync(active),
              })
            }
          >
            {active.state === "requested" ? U.withdraw : U.giveBack}
          </Button>
        )}
      </div>
      {active ? (
        <Descriptions
          columns={3}
          items={[
            { label: U.user, value: active.requesterName || active.requester },
            { label: U.purpose, value: active.purpose },
            { label: U.since, value: <Time value={active.createdAt} /> },
          ]}
        />
      ) : (
        <Notice type="info">{U.none}</Notice>
      )}
      <DataTable<HostRequest> inset noFoot rowKey={(r) => r.id} columns={cols} data={reqs.data ?? []} query={reqs} empty={{ title: U.empty }} />
      <FormModal
        open={open}
        width={460}
        title={U.registerTitle}
        submitText={U.register}
        submitting={reg.isPending}
        onClose={() => setOpen(false)}
        onSubmit={() => {
          if (purpose.trim()) reg.mutate();
        }}
      >
        <Form layout="vertical">
          {!!reg.error && <Notice type="error">{errorText(reg.error)}</Notice>}
          <Form.Item label={U.purposeLabel} required>
            <Input.TextArea rows={3} value={purpose} onChange={(e) => setPurpose(e.target.value)} placeholder={U.purposePlaceholder} />
          </Form.Item>
        </Form>
      </FormModal>
    </div>
  );
}

function HistoryTab({ env, host }: { env: string; host: Host }) {
  const H = D.history;
  const hist = useObjectHistory(env, host.id);
  const cols: Column<HistoryEntry>[] = [
    { key: "time", title: H.cols.time, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.at} /> },
    { key: "actor", title: H.cols.actor, width: 132, render: (_, r) => r.actor },
    { key: "action", title: H.cols.action, width: 160, render: (_, r) => <Mono>{r.action}</Mono> },
    { key: "reason", title: H.cols.reason, render: (_, r) => r.reason || msg.common.empty },
    { key: "rev", title: H.cols.revision, width: 84, render: (_, r) => `V${r.revision}` },
  ];
  return <DataTable<HistoryEntry> inset noFoot rowKey={(r) => String(r.seq)} columns={cols} data={hist.data ?? []} query={hist} empty={{ title: H.empty }} />;
}
