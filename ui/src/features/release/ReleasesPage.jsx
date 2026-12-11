// 发布记录、软件制品与配置版本（P6-06，DESIGN.md 7.12 + P5-05 并发上限与 SSE 事件流）。
import React, { useEffect, useState } from "react";
import {
  Button,
  CopyText,
  DataTable,
  Descriptions,
  Drawer,
  FormField,
  Input,
  LogViewer,
  Modal,
  PageCard,
  SearchInput,
  Select,
  StatusDot,
  Tabs,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { subscribeEventStream } from "../../lib/request/stream";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatBytes, formatTime, normalizeList } from "../../lib/format";

export default function ReleasesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState("releases"); // releases | artifacts | configs
  const [keyword, setKeyword] = useState("");
  const [selected, setSelected] = useState(null);
  const [events, setEvents] = useState([]);
  const [createOpen, setCreateOpen] = useState(false);

  const [form, setForm] = useState({
    application: "demo-app",
    environment: "staging",
    artifactId: "",
    configVersionId: "",
    nodeIds: "",
    maxConcurrentDownloads: "4",
    maxConcurrentInstalls: "2",
  });

  const releasesQ = useQuery(
    ["releases", activeEnvId],
    () => api.get(envPath(activeEnvId, "/releases")),
    { enabled: Boolean(activeEnvId) && tab === "releases", pollMs: 10000 },
  );
  const artifactsQ = useQuery(
    ["release-artifacts", activeEnvId],
    () => api.get(envPath(activeEnvId, "/artifacts")),
    { enabled: Boolean(activeEnvId) && (tab === "artifacts" || createOpen) },
  );
  const configsQ = useQuery(
    ["release-configs", activeEnvId],
    () => api.get(envPath(activeEnvId, "/configs")),
    { enabled: Boolean(activeEnvId) && (tab === "configs" || createOpen) },
  );
  const nodesQ = useQuery(
    ["release-nodes", activeEnvId],
    () => api.get(envPath(activeEnvId, "/nodes")),
    { enabled: Boolean(activeEnvId) && createOpen },
  );

  useEffect(() => {
    if (!selected?.id || !activeEnvId) return undefined;
    setEvents([]);
    return subscribeEventStream(envPath(activeEnvId, `/releases/${encodeURIComponent(selected.id)}/events`), {
      onEvent: (ev) => {
        setEvents((prev) => [...prev.slice(-199), typeof ev.data === "string" ? ev.data : JSON.stringify(ev.data)]);
      },
    });
  }, [selected?.id, activeEnvId]);

  async function createRelease() {
    try {
      const nodeList = form.nodeIds.split(/[,\s]+/).map((s) => s.trim()).filter(Boolean);
      await api.post(envPath(activeEnvId, "/releases"), {
        application: form.application.trim(),
        environment: form.environment.trim(),
        artifactId: form.artifactId || undefined,
        configVersionId: form.configVersionId || undefined,
        nodes: nodeList,
        maxConcurrentDownloads: Number(form.maxConcurrentDownloads) || 4,
        maxConcurrentInstalls: Number(form.maxConcurrentInstalls) || 2,
      }, { idempotent: true });
      toast.success("发布任务已创建");
      setCreateOpen(false);
      releasesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runReleaseAction(id, action) {
    try {
      await api.post(envPath(activeEnvId, `/releases/${encodeURIComponent(id)}/${action}`), {}, { idempotent: true });
      toast.success(`已触发发布动作：${action}`);
      releasesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  const releases = normalizeList(releasesQ.data).filter((r) =>
    !keyword.trim() || `${r.id || ""} ${r.application || ""} ${r.environment || ""}`.toLowerCase().includes(keyword.trim().toLowerCase()),
  );

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "releases", label: "发布记录", count: normalizeList(releasesQ.data).length },
          { key: "artifacts", label: "发布制品" },
          { key: "configs", label: "配置文件" },
        ]}
      />

      {tab === "releases" ? (
        <>
          <Toolbar
            updatedAt={releasesQ.updatedAt}
            onRefresh={releasesQ.refetch}
            refreshing={releasesQ.refreshing}
            hasFilter={Boolean(keyword)}
            onReset={() => setKeyword("")}
            left={<SearchInput value={keyword} onChange={setKeyword} placeholder="搜索发布单号、应用或目标" />}
            right={<Button variant="primary" icon="plus" onClick={() => setCreateOpen(true)}>新建发布</Button>}
          />
          <DataTable
            loading={releasesQ.loading}
            error={releasesQ.error}
            onRetry={releasesQ.refetch}
            rows={releases}
            emptyTitle="暂无发布记录"
            columns={[
              { key: "id", title: "发布单号", mono: true, render: (r) => <Button variant="link" onClick={() => setSelected(r)}>{r.id}</Button> },
              { key: "application", title: "应用", render: (r) => <span className="name">{r.application}</span> },
              { key: "environment", title: "部署目标", render: (r) => <Tag>{r.environment}</Tag> },
              { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
              { key: "actor", title: "发起人" },
              { key: "createdAt", title: "开始时间", num: true, render: (r) => formatTime(r.createdAt) },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Button variant="link" onClick={() => setSelected(r)}>详情</Button>
                    <Button variant="link" onClick={() => runReleaseAction(r.id, "retry")}>重试</Button>
                    <Button variant="link" onClick={() => runReleaseAction(r.id, "rollback")}>回退</Button>
                    <Button variant="link" className="danger-text" onClick={() => runReleaseAction(r.id, "cancel")}>取消</Button>
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : null}

      {tab === "artifacts" ? (
        <DataTable
          loading={artifactsQ.loading}
          error={artifactsQ.error}
          onRetry={artifactsQ.refetch}
          rows={normalizeList(artifactsQ.data)}
          emptyTitle="暂无发布制品"
          columns={[
            { key: "name", title: "制品名称", render: (r) => <span className="name">{r.name || r.application}</span> },
            { key: "version", title: "版本", mono: true },
            { key: "packageFormat", title: "格式", render: (r) => <Tag>{r.packageFormat || r.format || "executable"}</Tag> },
            { key: "sizeBytes", title: "大小", num: true, render: (r) => formatBytes(r.sizeBytes || r.size) },
            { key: "sha256", title: "SHA-256", render: (r) => <CopyText text={r.sha256 || r.digest} truncate /> },
            { key: "createdAt", title: "上传时间", num: true, render: (r) => formatTime(r.createdAt) },
          ]}
        />
      ) : null}

      {tab === "configs" ? (
        <DataTable
          loading={configsQ.loading}
          error={configsQ.error}
          onRetry={configsQ.refetch}
          rows={normalizeList(configsQ.data)}
          emptyTitle="暂无配置文件"
          columns={[
            { key: "name", title: "配置名称", render: (r) => <span className="name">{r.name || r.fileName}</span> },
            { key: "application", title: "应用" },
            { key: "environment", title: "目标", render: (r) => <Tag>{r.environment || "—"}</Tag> },
            { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
          ]}
        />
      ) : null}

      <Modal
        open={createOpen}
        title="新建软件发布"
        onClose={() => setCreateOpen(false)}
        footer={(
          <>
            <Button onClick={() => setCreateOpen(false)}>取消</Button>
            <Button variant="primary" onClick={createRelease}>发起发布</Button>
          </>
        )}
      >
        <FormField label="应用标识" required><Input value={form.application} onChange={(e) => setForm({ ...form, application: e.target.value })} /></FormField>
        <FormField label="部署目标" required help="受保护目标请通过“变更管理”提交审批与分批放行。"><Input value={form.environment} onChange={(e) => setForm({ ...form, environment: e.target.value })} /></FormField>
        <FormField label="制品">
          <Select
            value={form.artifactId}
            placeholder="选择制品"
            onChange={(e) => setForm({ ...form, artifactId: e.target.value })}
            options={normalizeList(artifactsQ.data).map((a) => ({ value: a.id, label: `${a.name || a.application} ${a.version || ""}` }))}
          />
        </FormField>
        <FormField label="目标节点（逗号分隔）" help={`可用节点：${normalizeList(nodesQ.data).map((n) => n.name || n.id).slice(0, 6).join(", ") || "暂无"}`}>
          <Input value={form.nodeIds} placeholder="node-1, node-2" onChange={(e) => setForm({ ...form, nodeIds: e.target.value })} />
        </FormField>
        <div className="row">
          <div style={{ flex: 1 }}>
            <FormField label="并发下载上限"><Input type="number" min="1" value={form.maxConcurrentDownloads} onChange={(e) => setForm({ ...form, maxConcurrentDownloads: e.target.value })} /></FormField>
          </div>
          <div style={{ flex: 1 }}>
            <FormField label="并发安装上限"><Input type="number" min="1" value={form.maxConcurrentInstalls} onChange={(e) => setForm({ ...form, maxConcurrentInstalls: e.target.value })} /></FormField>
          </div>
        </div>
      </Modal>

      <Drawer open={Boolean(selected)} title={`发布详情 · ${selected?.id || ""}`} onClose={() => setSelected(null)}>
        {selected ? (
          <div className="col fill" style={{ gap: 16 }}>
            <Descriptions
              cols={2}
              items={[
                { label: "发布单号", value: <CopyText text={selected.id} /> },
                { label: "状态", value: <StatusDot status={selected.status} /> },
                { label: "应用", value: selected.application },
                { label: "部署目标", value: selected.environment },
                { label: "发起人", value: selected.actor },
                { label: "创建时间", value: formatTime(selected.createdAt) },
              ]}
            />
            <div className="card stack fill" style={{ minHeight: 280 }}>
              <LogViewer lines={events} emptyText="正在订阅 SSE 实时事件流…" />
            </div>
          </div>
        ) : null}
      </Drawer>
    </PageCard>
  );
}
