// 脚本仓库（P6-11，DESIGN.md 7.10：草稿 → 提交批准 → 独立审批人批准/撤销 + 高危规则校验）。
import React, { useState } from "react";
import {
  Button,
  CodeEditor,
  CopyText,
  DataTable,
  Drawer,
  FormField,
  Input,
  PageCard,
  Segmented,
  StatusDot,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function ScriptsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [form, setForm] = useState({ name: "", language: "shell", content: "#!/usr/bin/env bash\nset -euo pipefail\necho ok\n", description: "" });

  const q = useQuery(["ops-scripts", activeEnvId], () => api.get(envPath(activeEnvId, "/ops/scripts")), { enabled: Boolean(activeEnvId) });

  async function saveScript() {
    if (!form.name.trim() || !form.content.trim()) {
      toast.warning("请填写脚本名称和内容");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/ops/scripts"), form);
      toast.success("脚本已保存（通过高危脚本规则检查）");
      setDrawerOpen(false);
      q.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function scriptAction(id, action) {
    try {
      await api.post(envPath(activeEnvId, `/ops/scripts/${encodeURIComponent(id)}/actions/${action}`), { reason: "运维审批处理" });
      toast.success(`脚本状态已更新：${action}`);
      q.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setDrawerOpen(true)}>新建脚本</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无受管脚本"
        columns={[
          { key: "name", title: "脚本名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "language", title: "语言", render: (r) => <Tag>{r.language || "shell"}</Tag> },
          { key: "sha256", title: "SHA-256", render: (r) => <CopyText text={r.sha256 || r.contentSha256} truncate /> },
          { key: "status", title: "审批状态", render: (r) => <StatusDot status={r.status || r.approvalStatus} /> },
          { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <div className="actions">
                <Button variant="link" onClick={() => scriptAction(r.id, "submit")}>提交批准</Button>
                <Button variant="link" onClick={() => scriptAction(r.id, "approve")}>批准</Button>
                <Button variant="link" className="danger-text" onClick={() => scriptAction(r.id, "revoke")}>撤销</Button>
              </div>
            ),
          },
        ]}
      />
      <Drawer
        open={drawerOpen}
        title="新建运维脚本"
        onClose={() => setDrawerOpen(false)}
        footer={<><Button onClick={() => setDrawerOpen(false)}>取消</Button><Button variant="primary" onClick={saveScript}>校验并保存</Button></>}
      >
        <FormField label="脚本名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="脚本语言">
          <Segmented value={form.language} onChange={(v) => setForm({ ...form, language: v })} options={[{ value: "shell", label: "Shell" }, { value: "python", label: "Python" }]} />
        </FormField>
        <FormField label="脚本内容" required><CodeEditor language={form.language} value={form.content} onChange={(v) => setForm({ ...form, content: v })} /></FormField>
      </Drawer>
    </PageCard>
  );
}
