// 执行节点（P6-09，DESIGN.md 7.15 / 22-node-inspection.png：Go Agent、Salt 主控/归属/受管文件、双通道在线巡检）。
import React, { useState } from "react";
import {
  Button,
  CopyText,
  DataTable,
  FormField,
  Input,
  Modal,
  OneTimeSecret,
  PageCard,
  Segmented,
  StatTile,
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

export default function NodesPage({ initialTab = "agents" }) {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState(initialTab); // agents | salt | inspection
  const [saltSub, setSaltSub] = useState("masters"); // masters | bindings | files
  const [rotatedSecret, setRotatedSecret] = useState(null);
  const [masterOpen, setMasterOpen] = useState(false);
  const [masterForm, setMasterForm] = useState({ address: "", endpoint: "", username: "", password: "" });
  const [bindingOpen, setBindingOpen] = useState(false);
  const [bindingForm, setBindingForm] = useState({ hostIp: "", masterId: "", minionId: "" });
  const [fileOpen, setFileOpen] = useState(false);
  const [fileForm, setFileForm] = useState({ sourceUri: "salt://hiops/app.conf", targetPath: "/opt/hiops/files/app.conf", sha256: "" });
  const [inspectReport, setInspectReport] = useState(null);
  const [inspectBusy, setInspectBusy] = useState(false);

  const nodesQ = useQuery(["nodes", activeEnvId], () => api.get(envPath(activeEnvId, "/nodes")), { enabled: Boolean(activeEnvId) && tab === "agents" });
  const mastersQ = useQuery(["salt-masters", activeEnvId], () => api.get(envPath(activeEnvId, "/salt/masters")), { enabled: Boolean(activeEnvId) && tab === "salt" && saltSub === "masters" });
  const bindingsQ = useQuery(["salt-bindings", activeEnvId], () => api.get(envPath(activeEnvId, "/salt/bindings")), { enabled: Boolean(activeEnvId) && tab === "salt" && saltSub === "bindings" });
  const filesQ = useQuery(["salt-files", activeEnvId], () => api.get(envPath(activeEnvId, "/salt/managed-files")), { enabled: Boolean(activeEnvId) && tab === "salt" && saltSub === "files" });

  async function runInspection() {
    setInspectBusy(true);
    try {
      const res = await api.post(envPath(activeEnvId, "/salt/inspect"), {});
      setInspectReport(res);
      toast.success("执行节点双通道巡检已完成");
    } catch (err) {
      toast.error(err.message);
    } finally {
      setInspectBusy(false);
    }
  }

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "agents", label: "Go Agent" },
          { key: "salt", label: "Salt 通道" },
          { key: "inspection", label: "节点巡检" },
        ]}
      />

      {tab === "agents" ? (
        <>
          <Toolbar updatedAt={nodesQ.updatedAt} onRefresh={nodesQ.refetch} />
          {rotatedSecret ? (
            <div style={{ padding: "0 24px 12px" }}>
              <OneTimeSecret title="轮换后的新节点凭据" secret={rotatedSecret} onClose={() => setRotatedSecret(null)} />
            </div>
          ) : null}
          <DataTable
            loading={nodesQ.loading}
            error={nodesQ.error}
            onRetry={nodesQ.refetch}
            rows={normalizeList(nodesQ.data)}
            emptyTitle="暂无已登记 Go Agent 节点"
            columns={[
              { key: "name", title: "节点名", mono: true, render: (r) => <span className="name">{r.name || r.id}</span> },
              { key: "address", title: "地址", mono: true },
              { key: "environment", title: "部署目标", render: (r) => <Tag>{r.environment || "—"}</Tag> },
              { key: "status", title: "状态", render: (r) => <StatusDot status={r.disabledAt ? "disabled" : r.online ? "online" : "offline"} /> },
              { key: "lastSeen", title: "最近心跳", num: true, render: (r) => formatTime(r.lastSeen) },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Button
                      variant="link"
                      onClick={async () => {
                        try {
                          const res = await api.post(envPath(activeEnvId, `/nodes/${encodeURIComponent(r.id)}/rotate`), {});
                          setRotatedSecret(res.token || res.credential || JSON.stringify(res));
                          nodesQ.refetch();
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      轮换凭据
                    </Button>
                    <Button
                      variant="link"
                      className="danger-text"
                      onClick={async () => {
                        try {
                          await api.post(envPath(activeEnvId, `/nodes/${encodeURIComponent(r.id)}/offline`), {});
                          toast.success("节点已停用");
                          nodesQ.refetch();
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      停用
                    </Button>
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : null}

      {tab === "salt" ? (
        <>
          <Toolbar
            left={(
              <Segmented
                value={saltSub}
                onChange={setSaltSub}
                options={[
                  { value: "masters", label: "Salt 主控" },
                  { value: "bindings", label: "Minion 归属" },
                  { value: "files", label: "受管文件" },
                ]}
              />
            )}
            right={saltSub === "masters"
              ? <Button variant="primary" icon="plus" onClick={() => setMasterOpen(true)}>登记主控</Button>
              : saltSub === "bindings"
                ? <Button variant="primary" icon="plus" onClick={() => setBindingOpen(true)}>登记归属</Button>
                : <Button variant="primary" icon="plus" onClick={() => setFileOpen(true)}>登记受管文件</Button>}
          />
          {saltSub === "masters" ? (
            <DataTable
              loading={mastersQ.loading}
              error={mastersQ.error}
              onRetry={mastersQ.refetch}
              rows={normalizeList(mastersQ.data)}
              emptyTitle="尚未登记 Salt 主控"
              columns={[
                { key: "address", title: "主控地址", mono: true },
                { key: "endpoint", title: "API 端点", mono: true },
                { key: "username", title: "用户名" },
                { key: "hasPassword", title: "凭据", render: (r) => <Tag tone={r.hasPassword ? "success" : "neutral"}>{r.hasPassword ? "已设置" : "未设置"}</Tag> },
                { key: "status", title: "状态", render: (r) => <StatusDot status={r.running || r.status || "online"} /> },
              ]}
            />
          ) : saltSub === "bindings" ? (
            <DataTable
              loading={bindingsQ.loading}
              rows={normalizeList(bindingsQ.data)}
              emptyTitle="暂无 Minion 归属绑定"
              columns={[
                { key: "hostIp", title: "主机 IP", mono: true },
                { key: "masterId", title: "主控 ID", mono: true },
                { key: "minionId", title: "Minion ID", mono: true },
              ]}
            />
          ) : (
            <DataTable
              loading={filesQ.loading}
              rows={normalizeList(filesQ.data)}
              emptyTitle="暂无受管文件规则"
              columns={[
                { key: "sourceUri", title: "来源文件", mono: true },
                { key: "targetPath", title: "受管目标路径（/opt/hiops/files/）", mono: true },
                { key: "sha256", title: "SHA-256", render: (r) => <CopyText text={r.sha256} truncate /> },
              ]}
            />
          )}
        </>
      ) : null}

      {tab === "inspection" ? (
        <div className="scroll fill card-pad">
          <div className="col" style={{ gap: 16 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
              <Button variant="primary" icon="play" loading={inspectBusy} onClick={runInspection}>开始双通道巡检</Button>
              {inspectReport?.inspectedAt ? <span className="hint num">最近巡检：{formatTime(inspectReport.inspectedAt)}</span> : null}
            </div>
            {inspectReport ? (
              <>
                <div className="stats">
                  <StatTile label="Go Agent 节点总数" value={inspectReport.totalNodes || 0} unit="台" />
                  <StatTile label="在线节点" value={inspectReport.onlineNodes || 0} unit="台" />
                  <StatTile label="Salt 主控 / 归属" value={`${inspectReport.saltMasters || 0} / ${inspectReport.saltBindings || 0}`} />
                  <StatTile label="受管文件规则" value={inspectReport.managedFiles || 0} unit="条" />
                </div>
                <div className="card stack">
                  <DataTable
                    compact
                    inset
                    rows={normalizeList(inspectReport.nodeFindings)}
                    emptyTitle="暂无巡检发现"
                    columns={[
                      { key: "name", title: "节点名", mono: true },
                      { key: "address", title: "IP", mono: true },
                      { key: "channel", title: "执行通道", render: (r) => <Tag>{r.channel || "Go Agent"}</Tag> },
                      { key: "status", title: "巡检结论", render: (r) => <StatusDot status={r.status} /> },
                      { key: "suggestion", title: "处理建议" },
                    ]}
                  />
                </div>
              </>
            ) : null}
          </div>
        </div>
      ) : null}

      <Modal open={masterOpen} title="登记 Salt 主控" onClose={() => setMasterOpen(false)} footer={<><Button onClick={() => setMasterOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/salt/masters"), masterForm);
          toast.success("Salt 主控已登记");
          setMasterOpen(false);
          mastersQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="主控地址" required><Input value={masterForm.address} placeholder="10.0.0.10" onChange={(e) => setMasterForm({ ...masterForm, address: e.target.value })} /></FormField>
        <FormField label="API 端点（HTTPS）" required><Input value={masterForm.endpoint} placeholder="https://salt.internal:8000" onChange={(e) => setMasterForm({ ...masterForm, endpoint: e.target.value })} /></FormField>
        <FormField label="用户名" required><Input value={masterForm.username} onChange={(e) => setMasterForm({ ...masterForm, username: e.target.value })} /></FormField>
        <FormField label="口令（密文加密只写不读）" required><Input type="password" value={masterForm.password} onChange={(e) => setMasterForm({ ...masterForm, password: e.target.value })} /></FormField>
      </Modal>

      <Modal open={bindingOpen} title="登记 Minion 归属" onClose={() => setBindingOpen(false)} footer={<><Button onClick={() => setBindingOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.put(envPath(activeEnvId, "/salt/bindings"), bindingForm);
          toast.success("Minion 归属已登记");
          setBindingOpen(false);
          bindingsQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="主机 IP" required><Input value={bindingForm.hostIp} onChange={(e) => setBindingForm({ ...bindingForm, hostIp: e.target.value })} /></FormField>
        <FormField label="主控 ID" required><Input value={bindingForm.masterId} onChange={(e) => setBindingForm({ ...bindingForm, masterId: e.target.value })} /></FormField>
        <FormField label="Minion ID" required><Input value={bindingForm.minionId} onChange={(e) => setBindingForm({ ...bindingForm, minionId: e.target.value })} /></FormField>
      </Modal>

      <Modal open={fileOpen} title="登记受管文件规则" onClose={() => setFileOpen(false)} footer={<><Button onClick={() => setFileOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.put(envPath(activeEnvId, "/salt/managed-files"), fileForm);
          toast.success("受管文件规则已登记");
          setFileOpen(false);
          filesQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="来源 URI（salt://...）" required><Input value={fileForm.sourceUri} onChange={(e) => setFileForm({ ...fileForm, sourceUri: e.target.value })} /></FormField>
        <FormField label="目标路径（必须在 /opt/hiops/files/ 下）" required><Input value={fileForm.targetPath} onChange={(e) => setFileForm({ ...fileForm, targetPath: e.target.value })} /></FormField>
        <FormField label="SHA-256 摘要（64 位十六进制）" required><Input value={fileForm.sha256} onChange={(e) => setFileForm({ ...fileForm, sha256: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
