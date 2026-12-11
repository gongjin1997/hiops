// 服务检查（P6-13，DESIGN.md 7.16：自研 HTTP/TCP/进程/脚本周期检查、手动试运行与检查历史）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  Select,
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

export default function ChecksPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState("checks"); // checks | runs
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", checkType: "http", target: "https://", intervalSeconds: "60" });

  const checksQ = useQuery(["monitor-checks", activeEnvId], () => api.get(envPath(activeEnvId, "/checks")), { enabled: Boolean(activeEnvId) });
  const runsQ = useQuery(["monitor-check-runs", activeEnvId], () => api.get(envPath(activeEnvId, "/check-runs")), { enabled: Boolean(activeEnvId) && tab === "runs" });

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "checks", label: "检查项定义", count: normalizeList(checksQ.data).length },
          { key: "runs", label: "检查运行历史" },
        ]}
      />
      {tab === "checks" ? (
        <>
          <Toolbar updatedAt={checksQ.updatedAt} onRefresh={checksQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建服务检查</Button>} />
          <DataTable
            loading={checksQ.loading}
            error={checksQ.error}
            onRetry={checksQ.refetch}
            rows={normalizeList(checksQ.data)}
            emptyTitle="暂无服务检查项"
            columns={[
              { key: "name", title: "检查名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "checkType", title: "检查类型", render: (r) => <Tag>{r.checkType || r.kind || "http"}</Tag> },
              { key: "target", title: "目标", mono: true },
              { key: "intervalSeconds", title: "周期（秒）", num: true },
              { key: "lastStatus", title: "最近结果", render: (r) => <StatusDot status={r.lastStatus || "pending"} /> },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Button variant="link" onClick={async () => {
                      try {
                        await api.post(envPath(activeEnvId, `/checks/${encodeURIComponent(r.id)}/run`), {});
                        toast.success("已触发一次立即检查");
                        checksQ.refetch();
                      } catch (err) { toast.error(err.message); }
                    }}>立即检查</Button>
                    <Button variant="link" className="danger-text" onClick={async () => {
                      try {
                        await api.del(envPath(activeEnvId, `/checks/${encodeURIComponent(r.id)}`));
                        checksQ.refetch();
                        toast.success("已删除检查项");
                      } catch (err) { toast.error(err.message); }
                    }}>删除</Button>
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : (
        <>
          <Toolbar updatedAt={runsQ.updatedAt} onRefresh={runsQ.refetch} />
          <DataTable
            loading={runsQ.loading}
            rows={normalizeList(runsQ.data)}
            emptyTitle="暂无检查历史"
            columns={[
              { key: "id", title: "运行编号", mono: true },
              { key: "checkName", title: "检查项", render: (r) => r.checkName || r.checkId },
              { key: "status", title: "判定", render: (r) => <StatusDot status={r.status} /> },
              { key: "createdAt", title: "时间", num: true, render: (r) => formatTime(r.createdAt) },
            ]}
          />
        </>
      )}

      <Modal open={open} title="新建服务检查项" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/checks"), { ...form, intervalSeconds: Number(form.intervalSeconds) || 60 });
          toast.success("服务检查项已创建");
          setOpen(false);
          checksQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="检查名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="检查类型">
          <Select value={form.checkType} onChange={(e) => setForm({ ...form, checkType: e.target.value })} options={[{ value: "http", label: "HTTP 探测" }, { value: "tcp", label: "TCP 端口" }, { value: "process", label: "节点进程" }, { value: "script", label: "已批准脚本" }]} />
        </FormField>
        <FormField label="目标地址 / 端口" required><Input value={form.target} onChange={(e) => setForm({ ...form, target: e.target.value })} /></FormField>
        <FormField label="周期（秒）"><Input type="number" value={form.intervalSeconds} onChange={(e) => setForm({ ...form, intervalSeconds: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
