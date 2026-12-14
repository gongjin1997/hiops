// 执行节点（DESIGN.md 7.15，P1）：三页签（Go Agent、Salt、巡检）；支持表格与蜂窝视图、凭据轮换、Agent 维护与受管文件查看。
import { useMemo, useState } from "react";
import { useParams } from "react-router";
import { Button, Form, Input, Modal, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { NotFound } from "@/components/Guard/Guard";
import { HexGrid, type HexGroup, type HexItem } from "@/components/Hex/HexGrid";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { OneTimeSecret } from "@/components/Overlay/OneTimeSecret";
import { Descriptions } from "@/components/Info/Info";
import { LinkButton } from "@/components/IconButton/IconButton";
import { EmptyState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatTime } from "@/lib/format";
import { useListState } from "@/lib/list";
import { usePageCrumbs } from "@/lib/page/meta";
import { errorText, useAction } from "@/lib/query/action";
import {
  agentStatus,
  assetKeys,
  disableNode,
  provisionNode,
  rotateNode,
  useAgentNodes,
  useManagedNodeFiles,
  type AgentNode,
  type ManagedNodeFile,
} from "../api";
import { EnrollDrawer } from "../sections/EnrollDrawer";
import { NodesInspectionSection, NodesSaltSection, useNodeView } from "../sections/NodesSaltInspectSection";
import { agentTone } from "../util";
import s from "../assets.module.css";

const N = msg.assets.nodes;
const AG = N.agents;
const TABS = ["agents", "salt", "inspection"] as const;
type NodesTab = (typeof TABS)[number];

export function NodesPage() {
  const env = useRequiredEnvId();
  const { tab = "agents" } = useParams();
  const known = TABS.includes(tab as NodesTab);
  const active = tab as NodesTab;

  usePageCrumbs([known && { label: N.tabs[active] }]);
  if (!known) return <NotFound />;

  return (
    <PageCard>
      <CardTabs
        label={msg.shell.nav["assets.nodes"]}
        active={active}
        items={TABS.map((k) => ({ key: k, label: N.tabs[k], to: envHref(env, `assets/nodes/${k}`) }))}
      />
      {active === "agents" && <AgentsTab key={env} env={env} />}
      {active === "salt" && <NodesSaltSection env={env} />}
      {active === "inspection" && <NodesInspectionSection key={env} env={env} />}
    </PageCard>
  );
}

function agentLabel(status: string) {
  return (msg.status.agent as Record<string, string>)[status] ?? status;
}

function AgentsTab({ env }: { env: string }) {
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const list = useListState({ filterKeys: ["status"] });
  const canWrite = perms.has("node.agent:write");
  const nodes = useAgentNodes(env);

  const [enrollOpen, setEnrollOpen] = useState(false);
  const [rotated, setRotated] = useState<{ name: string; token: string } | null>(null);
  const [maintainNode, setMaintainNode] = useState<AgentNode | null>(null);
  const [filesNode, setFilesNode] = useState<AgentNode | null>(null);

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase();
    const st = list.filters.status;
    return (nodes.data ?? []).filter((n) => {
      if (n.projectId !== env) return false;
      const cur = agentStatus(n);
      if (st && cur !== st) return false;
      if (!kw) return true;
      return n.name.toLowerCase().includes(kw) || n.address.includes(kw);
    });
  }, [env, nodes.data, list.q, list.filters.status]);

  const view = useNodeView(rows.map(n => n.id), list.pageSize);
  const detail = rows.find(n => n.id === view.detail);
  const page = Math.min(list.page, Math.max(1, Math.ceil(rows.length / list.pageSize)));
  const hexData = useMemo(() => {
    const counts: Record<string, number> = { ok: 0, err: 0, idle: 0 };
    const byTarget = new Map<string, HexItem[]>();
    for (const n of rows) {
      const st = agentStatus(n);
      const state = st === "online" ? "ok" : st === "offline" ? "err" : "idle";
      const why =
        st === "disabled"
          ? AG.whyDisabled
          : st === "registered"
            ? AG.whyRegistered
            : st === "online"
              ? AG.whyOnline(formatTime(n.lastSeen))
              : n.lastSeen
                ? AG.whyOffline(formatTime(n.lastSeen))
                : AG.whyOfflineNever;
      counts[state] = (counts[state] ?? 0) + 1;
      const g = n.environment;
      const arr = byTarget.get(g) ?? [];
      arr.push({ id: n.id, state, name: n.name, ip: n.address, why });
      byTarget.set(g, arr);
    }
    const groups: HexGroup[] = [...byTarget.entries()].map(([name, items]) => ({ key: name, name: name || AG.noTarget, items }));
    return { counts, groups };
  }, [rows]);

  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate: [assetKeys.nodes(env)],
    onSuccess: (res) => setRotated({ name: res.name, token: res.token }),
  });

  const disable = useAction((id: string) => disableNode(env, id), {
    invalidate: [assetKeys.nodes(env)],
    success: AG.disabled,
  });

  const cols: Column<AgentNode>[] = [
    { key: "name", title: AG.cols.name, render: (_, r) => <LinkButton onClick={() => view.open(r.id)}>{r.name}</LinkButton> },
    { key: "addr", title: AG.cols.address, width: 148, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: "target", title: AG.cols.target, width: 120, render: (_, r) => r.environment || msg.common.empty },
    {
      key: "st",
      title: AG.cols.status,
      width: 112,
      render: (_, r) => {
        const st = agentStatus(r);
        return <StatusDot tone={agentTone(st)}>{agentLabel(st)}</StatusDot>;
      },
    },
    { key: "seen", title: AG.cols.seen, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.lastSeen} /> },
    {
      key: "ops",
      title: AG.cols.actions,
      width: 210,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "files", label: AG.files, onClick: () => setFilesNode(r) },
            canWrite && !r.disabledAt && { key: "maint", label: AG.maintain, onClick: () => setMaintainNode(r) },
            canWrite && !r.disabledAt && {
              key: "rot",
              label: AG.rotate,
              onClick: () =>
                void confirm({
                  title: AG.rotateTitle(r.name),
                  content: AG.rotateBody,
                  okText: AG.rotateOk,
                  warning: true,
                  onOk: () => rotate.mutateAsync(r.id),
                }),
            },
            canWrite && !r.disabledAt && {
              key: "dis",
              label: AG.disable,
              danger: true,
              onClick: () =>
                void confirm({
                  title: AG.disableTitle(r.name),
                  content: AG.disableBody,
                  okText: AG.disable,
                  danger: true,
                  onOk: () => disable.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    },
  ];

  return (
    <>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: AG.search }}
        filters={[
          {
            key: "status",
            label: AG.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: ["online", "offline", "registered", "disabled"].map(value => ({ value, label: agentLabel(value) })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={nodes.dataUpdatedAt || undefined}
        onRefresh={() => void nodes.refetch()}
        refreshing={nodes.isFetching}
        tools={view.switcher}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setEnrollOpen(true)}>
              {msg.assets.hosts.enroll}
            </Button>
          )
        }
      />

      {!view.hex ? (
        <DataTable<AgentNode>
          selection={view.selection}
          rowKey={(r) => r.id}
          columns={cols}
          data={rows.slice((page - 1) * list.pageSize, page * list.pageSize)}
          total={rows.length} page={page} pageSize={list.pageSize} onPageChange={list.setPage}
          query={nodes}
          empty={
            list.filtered
              ? { title: AG.noMatch, action: <Button size="small" onClick={list.reset}>{msg.common.reset}</Button> }
              : { title: AG.empty, description: AG.emptyDesc }
          }
        />
      ) : (
        <div className={s.hexBody}>
          {rows.length === 0 ? (
            <EmptyState title={AG.empty} description={AG.emptyDesc} />
          ) : (
            <>
              <div className={s.inlineRow} role="group" aria-label={msg.common.legend}>
                {(["ok", "err", "idle"] as const).map(st => (
                  <Button key={st} size="small" aria-pressed={!view.grid.hidden.includes(st)}
                    type={view.grid.hidden.includes(st) ? "text" : "default"} onClick={() => view.toggle(st)}>
                    <StatusDot tone={st === "ok" ? "success" : st === "err" ? "error" : "neutral"}>
                      {AG.hexLabels[st]} <b>{hexData.counts[st]}</b>
                    </StatusDot>
                  </Button>
                ))}
              </div>
              <HexGrid {...view.grid} mode="node" groups={hexData.groups} labels={AG.hexLabels} ariaLabel={AG.hexAria} />
              {view.summary}
            </>
          )}
        </div>
      )}

      <FormDrawer title={detail?.name ?? ""} size={480} open={!!detail} readOnly onClose={() => view.open("")} onSubmit={() => {}}>
        {detail && <Descriptions columns={1} items={[
          { label: AG.cols.address, value: <Mono>{detail.address}</Mono> },
          { label: AG.cols.target, value: detail.environment || AG.noTarget },
          { label: AG.cols.status, value: agentLabel(agentStatus(detail)) },
          { label: AG.cols.seen, value: <Time value={detail.lastSeen} /> },
        ]} />}
      </FormDrawer>
      <EnrollDrawer env={env} open={enrollOpen} onClose={() => setEnrollOpen(false)} />
      <Modal
        open={!!rotated}
        title={rotated ? AG.rotatedTitle(rotated.name) : ""}
        onCancel={() => setRotated(null)}
        footer={<Button type="primary" onClick={() => setRotated(null)}>{msg.common.close}</Button>}
        width={520}
      >
        {rotated && <OneTimeSecret secret={rotated.token} warning={AG.rotatedWarning} filename="agent-token.txt" />}
      </Modal>
      {maintainNode && <MaintainModal env={env} node={maintainNode} onClose={() => setMaintainNode(null)} />}
      {filesNode && <NodeFilesDrawer env={env} node={filesNode} onClose={() => setFilesNode(null)} />}
    </>
  );
}

function MaintainModal({ env, node, onClose }: { env: string; node: AgentNode; onClose: () => void }) {
  const M = N.maintain;
  const [form] = Form.useForm<{ action: "install" | "upgrade" | "uninstall"; version: string }>();
  const submit = useAction(
    (v: { action: "install" | "upgrade" | "uninstall"; version: string }) =>
      provisionNode(env, node.id, v.action, v.version.trim()),
    {
      success: M.queued,
      errorToast: false,
      onSuccess: onClose,
    },
  );
  return (
    <FormModal
      open
      width={480}
      title={M.title(node.name)}
      submitText={M.submit}
      submitting={submit.isPending}
      onClose={onClose}
      onSubmit={() => void form.validateFields().then((v) => submit.mutate(v))}
    >
      <Form form={form} layout="vertical" initialValues={{ action: "upgrade", version: "" }}>
        {!!submit.error && <Notice type="error">{errorText(submit.error)}</Notice>}
        <Form.Item name="action" label={M.action}>
          <Select options={Object.entries(M.actions).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        <Form.Item name="version" label={M.version} extra={M.versionHelp} rules={[{ required: true, message: M.versionRequired }]}>
          <Input />
        </Form.Item>
      </Form>
    </FormModal>
  );
}

function NodeFilesDrawer({ env, node, onClose }: { env: string; node: AgentNode; onClose: () => void }) {
  const files = useManagedNodeFiles(env, node.id);
  const raw = files.data;
  const items: ManagedNodeFile[] = Array.isArray(raw)
    ? raw
    : raw && typeof raw === "object" && "items" in raw && Array.isArray((raw as { items: unknown }).items)
      ? ((raw as { items: ManagedNodeFile[] }).items)
      : [];
  return (
    <FormDrawer open size={720} title={AG.filesTitle(node.name)} readOnly onClose={onClose} onSubmit={onClose}>
      <DataTable<ManagedNodeFile>
        inset
        noFoot
        rowKey={(r) => String(r.destination ?? r.path ?? Math.random())}
        columns={[
          { key: "dst", title: N.salt.files.cols.destination, render: (_, r) => <Mono>{String(r.destination ?? r.path ?? msg.common.empty)}</Mono> },
          { key: "sha", title: N.salt.files.cols.sha256, width: 160, render: (_, r) => <Mono>{r.sha256 ? String(r.sha256).slice(0, 12) : msg.common.empty}</Mono> },
        ]}
        data={items}
        query={files}
        empty={{ title: AG.filesEmpty }}
      />
    </FormDrawer>
  );
}
