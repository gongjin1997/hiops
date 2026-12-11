// 主机资产（P6-09，DESIGN.md 7.6 & 7.13 / 11-hosts.png：唯一主机身份、双执行通道、生命周期、主机接入一次性凭证、软件与服务、资源申请）。
import React, { useMemo, useState } from "react";
import {
  Button,
  DataTable,
  Descriptions,
  Drawer,
  FormField,
  Input,
  Modal,
  OneTimeSecret,
  PageCard,
  SearchInput,
  StatusDot,
  Tabs,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function HostsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [keyword, setKeyword] = useState("");
  const [selected, setSelected] = useState(null);
  const [detailTab, setDetailTab] = useState("overview");
  const [addOpen, setAddOpen] = useState(false);
  const [enrollOpen, setEnrollOpen] = useState(false);
  const [hostForm, setHostForm] = useState({ name: "", ip: "", region: "", securityDomain: "" });
  const [enrollForm, setEnrollForm] = useState({ name: "", address: "", environment: "staging" });
  const [enrollSecret, setEnrollSecret] = useState(null);
  const [reqReason, setReqReason] = useState("");

  const hostsQ = useQuery(
    ["cmdb-hosts", activeEnvId],
    () => api.get(envPath(activeEnvId, "/hosts")),
    { enabled: Boolean(activeEnvId) },
  );
  const enrollmentsQ = useQuery(
    ["node-enrollments", activeEnvId],
    () => api.get(envPath(activeEnvId, "/node-enrollments")),
    { enabled: Boolean(activeEnvId) && enrollOpen },
  );
  const hostSvcQ = useQuery(
    ["host-services", activeEnvId],
    () => api.get(envPath(activeEnvId, "/host-services")).catch(() => []),
    { enabled: Boolean(activeEnvId && selected && detailTab === "services") },
  );
  const hostReqsQ = useQuery(
    ["host-requests", activeEnvId, selected?.id],
    () => api.get(envPath(activeEnvId, `/hosts/${encodeURIComponent(selected.id)}/requests`)).catch(() => []),
    { enabled: Boolean(activeEnvId && selected?.id && detailTab === "requests") },
  );

  const hosts = useMemo(() => {
    const q = keyword.trim().toLowerCase();
    return normalizeList(hostsQ.data).filter((h) => !q || `${h.name || h.hostName || ""} ${h.ip || h.address || ""}`.toLowerCase().includes(q));
  }, [hostsQ.data, keyword]);

  async function addHost() {
    if (!hostForm.name.trim() || !hostForm.ip.trim()) {
      toast.warning("请填写主机名与 IP 地址");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/hosts"), {
        name: hostForm.name.trim(),
        ip: hostForm.ip.trim(),
        region: hostForm.region.trim() || undefined,
        securityDomain: hostForm.securityDomain.trim() || undefined,
      });
      toast.success("主机资产已添加");
      setAddOpen(false);
      setHostForm({ name: "", ip: "", region: "", securityDomain: "" });
      hostsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function issueEnrollment() {
    if (!enrollForm.name.trim() || !enrollForm.address.trim()) {
      toast.warning("请填写节点名与主机地址");
      return;
    }
    try {
      const res = await api.post(envPath(activeEnvId, "/node-enrollments"), {
        name: enrollForm.name.trim(),
        address: enrollForm.address.trim(),
        environment: enrollForm.environment.trim() || "staging",
      });
      setEnrollSecret(res);
      enrollmentsQ.refetch();
      toast.success("已签发 15 分钟有效的主机接入凭证");
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function updateLifecycle(hostId, lifecycle) {
    try {
      await api.put(envPath(activeEnvId, `/hosts/${encodeURIComponent(hostId)}/lifecycle`), { lifecycle });
      toast.success(`主机生命周期已更新为 ${lifecycle}`);
      hostsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function submitResourceRequest(hostId) {
    if (!reqReason.trim()) {
      toast.warning("请填写申请用途");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, `/hosts/${encodeURIComponent(hostId)}/requests`), { reason: reqReason.trim() });
      toast.success("资源使用申请已提交至审批中心");
      setReqReason("");
      hostReqsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={hostsQ.updatedAt}
        onRefresh={hostsQ.refetch}
        hasFilter={Boolean(keyword)}
        onReset={() => setKeyword("")}
        left={<SearchInput value={keyword} onChange={setKeyword} placeholder="搜索主机名或 IP" />}
        right={(
          <>
            <Button icon="link" onClick={() => { setEnrollSecret(null); setEnrollOpen(true); }}>接入主机</Button>
            <Button variant="primary" icon="plus" onClick={() => setAddOpen(true)}>添加主机</Button>
          </>
        )}
      />
      <DataTable
        loading={hostsQ.loading}
        error={hostsQ.error}
        onRetry={hostsQ.refetch}
        rows={hosts}
        emptyTitle="暂无主机资产"
        emptyDesc="添加主机资产或签发一次性接入凭证安装 Go Agent。"
        columns={[
          { key: "name", title: "主机名", render: (r) => <Button variant="link" onClick={() => { setSelected(r); setDetailTab("overview"); }}>{r.name || r.hostName || r.id}</Button> },
          { key: "ip", title: "IP 地址", mono: true, render: (r) => r.ip || r.address || "—" },
          { key: "region", title: "区域", render: (r) => r.region || "—" },
          { key: "securityDomain", title: "安全域", render: (r) => r.securityDomain || "—" },
          { key: "lifecycle", title: "生命周期", render: (r) => <StatusDot status={r.lifecycle || "active"} /> },
          {
            key: "channel",
            title: "执行通道",
            render: (r) => (
              <div style={{ display: "flex", gap: 4 }}>
                {r.goNodeId ? <Tag tone="success">Go Agent</Tag> : null}
                {r.saltMinionId ? <Tag tone="info">Salt</Tag> : null}
                {!r.goNodeId && !r.saltMinionId ? <Tag>未接入</Tag> : null}
              </div>
            ),
          },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <div className="actions">
                <Button variant="link" onClick={() => { setSelected(r); setDetailTab("overview"); }}>详情</Button>
                <Button variant="link" onClick={() => { setEnrollForm({ name: r.name || r.hostName || "", address: r.ip || r.address || "", environment: "staging" }); setEnrollSecret(null); setEnrollOpen(true); }}>接入</Button>
              </div>
            ),
          },
        ]}
      />

      <Modal open={addOpen} title="添加主机资产" onClose={() => setAddOpen(false)} footer={<><Button onClick={() => setAddOpen(false)}>取消</Button><Button variant="primary" onClick={addHost}>保存</Button></>}>
        <FormField label="主机名" required><Input value={hostForm.name} onChange={(e) => setHostForm({ ...hostForm, name: e.target.value })} /></FormField>
        <FormField label="IP 地址" required><Input value={hostForm.ip} onChange={(e) => setHostForm({ ...hostForm, ip: e.target.value })} /></FormField>
        <FormField label="区域" optional><Input value={hostForm.region} onChange={(e) => setHostForm({ ...hostForm, region: e.target.value })} /></FormField>
        <FormField label="安全域" optional><Input value={hostForm.securityDomain} onChange={(e) => setHostForm({ ...hostForm, securityDomain: e.target.value })} /></FormField>
      </Modal>

      <Modal
        open={enrollOpen}
        size="xl"
        title="接入主机（签发 15 分钟一次性凭证）"
        onClose={() => { setEnrollSecret(null); setEnrollOpen(false); }}
        footer={<><Button onClick={() => { setEnrollSecret(null); setEnrollOpen(false); }}>关闭</Button><Button variant="primary" onClick={issueEnrollment}>签发一次性凭证</Button></>}
      >
        <div className="col" style={{ gap: 16 }}>
          <div className="row">
            <div style={{ flex: 1 }}><FormField label="主机 / 节点名" required><Input value={enrollForm.name} onChange={(e) => setEnrollForm({ ...enrollForm, name: e.target.value })} /></FormField></div>
            <div style={{ flex: 1 }}><FormField label="主机 IP" required><Input value={enrollForm.address} onChange={(e) => setEnrollForm({ ...enrollForm, address: e.target.value })} /></FormField></div>
            <div style={{ flex: 1 }}><FormField label="部署目标" required><Input value={enrollForm.environment} onChange={(e) => setEnrollForm({ ...enrollForm, environment: e.target.value })} /></FormField></div>
          </div>
          {enrollSecret ? (
            <OneTimeSecret
              title="主机接入一次性凭证（15 分钟有效）"
              secret={enrollSecret.token || enrollSecret.credential}
              expiresAt={enrollSecret.expiresAt}
              command={enrollSecret.installCommand || `hiops-agent enroll --server ${window.location.origin} --token-file /run/hiops-enroll.token`}
              onClose={() => setEnrollSecret(null)}
            />
          ) : null}
          <DataTable
            compact
            inset
            rows={normalizeList(enrollmentsQ.data)}
            emptyTitle="暂无近期接入记录"
            columns={[
              { key: "nodeName", title: "主机", mono: true, render: (r) => r.nodeName || r.name },
              { key: "address", title: "IP", mono: true },
              { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
              { key: "expiresAt", title: "到期时间", num: true, render: (r) => formatTime(r.expiresAt) },
            ]}
          />
        </div>
      </Modal>

      <Drawer open={Boolean(selected)} title={`主机详情 · ${selected?.name || selected?.hostName || ""}`} onClose={() => setSelected(null)}>
        {selected ? (
          <div className="col" style={{ gap: 16 }}>
            <Tabs
              activeKey={detailTab}
              onChange={setDetailTab}
              items={[
                { key: "overview", label: "概览与通道" },
                { key: "services", label: "软件与服务" },
                { key: "requests", label: "申请与分配" },
              ]}
            />
            {detailTab === "overview" ? (
              <div className="col" style={{ gap: 16 }}>
                <Descriptions
                  cols={2}
                  items={[
                    { label: "主机名", value: selected.name || selected.hostName },
                    { label: "IP 地址", value: selected.ip || selected.address, mono: true },
                    { label: "生命周期", value: <StatusDot status={selected.lifecycle || "active"} /> },
                    { label: "Go Agent 节点", value: selected.goNodeId || "未接入", mono: true },
                    { label: "Salt Minion", value: selected.saltMinionId || "未绑定", mono: true },
                    { label: "区域 / 安全域", value: `${selected.region || "—"} / ${selected.securityDomain || "—"}` },
                  ]}
                />
                <div style={{ display: "flex", gap: 8 }}>
                  <Button size="sm" onClick={() => updateLifecycle(selected.id, "active")}>设为使用中</Button>
                  <Button size="sm" onClick={() => updateLifecycle(selected.id, "maintenance")}>进入维护</Button>
                  <Button size="sm" variant="danger-outline" onClick={() => updateLifecycle(selected.id, "retired")}>退役主机</Button>
                </div>
              </div>
            ) : null}

            {detailTab === "services" ? (
              <DataTable
                compact
                inset
                loading={hostSvcQ.loading}
                rows={normalizeList(hostSvcQ.data)}
                emptyTitle="暂无已安装软件服务"
                columns={[
                  { key: "application", title: "应用", render: (r) => <span className="name">{r.application}</span> },
                  { key: "version", title: "版本", mono: true },
                  { key: "status", title: "进程状态", render: (r) => <StatusDot status={r.status} /> },
                ]}
              />
            ) : null}

            {detailTab === "requests" ? (
              <div className="col" style={{ gap: 12 }}>
                <FormField label="发起资源使用申请">
                  <div style={{ display: "flex", gap: 8 }}>
                    <Input value={reqReason} placeholder="填写使用目的与归还周期" onChange={(e) => setReqReason(e.target.value)} />
                    <Button variant="primary" onClick={() => submitResourceRequest(selected.id)}>提交申请</Button>
                  </div>
                </FormField>
                <DataTable
                  compact
                  inset
                  loading={hostReqsQ.loading}
                  rows={normalizeList(hostReqsQ.data)}
                  emptyTitle="暂无申请记录"
                  columns={[
                    { key: "requester", title: "申请人" },
                    { key: "reason", title: "用途" },
                    { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
                    { key: "createdAt", title: "时间", num: true, render: (r) => formatTime(r.createdAt) },
                  ]}
                />
              </div>
            ) : null}
          </div>
        ) : null}
      </Drawer>
    </PageCard>
  );
}
