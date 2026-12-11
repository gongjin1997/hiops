// 配置文件（P6-10，DESIGN.md 7.10：不可变修订版本、代码编辑器与修改差异对比）。
import React, { useState } from "react";
import {
  Button,
  CodeEditor,
  DataTable,
  DiffViewer,
  Drawer,
  FormField,
  Input,
  Modal,
  PageCard,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function ConfigFilesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [createOpen, setCreateOpen] = useState(false);
  const [form, setForm] = useState({ application: "demo-app", environment: "staging", name: "application.yaml", content: "" });
  const [selected, setSelected] = useState(null);

  const filesQ = useQuery(["config-files", activeEnvId], () => api.get(envPath(activeEnvId, "/configs")), { enabled: Boolean(activeEnvId) });
  const versQ = useQuery(
    ["config-file-vers", activeEnvId, selected?.id],
    () => api.get(envPath(activeEnvId, `/configs/${encodeURIComponent(selected.id)}/versions`)),
    { enabled: Boolean(activeEnvId && selected?.id) },
  );

  async function createFile() {
    if (!form.name.trim()) {
      toast.warning("请填写文件名");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/configs"), form);
      toast.success("配置文件已保存为新修订");
      setCreateOpen(false);
      filesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  const versions = normalizeList(versQ.data);

  return (
    <PageCard>
      <Toolbar updatedAt={filesQ.updatedAt} onRefresh={filesQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setCreateOpen(true)}>新建配置文件</Button>} />
      <DataTable
        loading={filesQ.loading}
        error={filesQ.error}
        onRetry={filesQ.refetch}
        rows={normalizeList(filesQ.data)}
        emptyTitle="暂无配置文件"
        columns={[
          { key: "name", title: "文件名", mono: true, render: (r) => <Button variant="link" onClick={() => setSelected(r)}>{r.name || r.fileName || r.id}</Button> },
          { key: "application", title: "所属应用" },
          { key: "environment", title: "部署目标", render: (r) => <Tag>{r.environment || "—"}</Tag> },
          { key: "version", title: "当前修订", mono: true, render: (r) => r.version || r.latestVersion || "V0" },
          { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>版本与对比</Button> },
        ]}
      />

      <Modal open={createOpen} size="lg" title="新建配置文件" onClose={() => setCreateOpen(false)} footer={<><Button onClick={() => setCreateOpen(false)}>取消</Button><Button variant="primary" onClick={createFile}>保存</Button></>}>
        <div className="row">
          <div style={{ flex: 1 }}><FormField label="所属应用" required><Input value={form.application} onChange={(e) => setForm({ ...form, application: e.target.value })} /></FormField></div>
          <div style={{ flex: 1 }}><FormField label="部署目标" required><Input value={form.environment} onChange={(e) => setForm({ ...form, environment: e.target.value })} /></FormField></div>
        </div>
        <FormField label="文件名（.yaml / .yml / .properties）" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="文件内容" required><CodeEditor language="yaml" value={form.content} onChange={(v) => setForm({ ...form, content: v })} /></FormField>
      </Modal>

      <Drawer open={Boolean(selected)} title={`配置文件修订 · ${selected?.name || selected?.id || ""}`} onClose={() => setSelected(null)}>
        <div className="col" style={{ gap: 16 }}>
          <DataTable
            compact
            inset
            loading={versQ.loading}
            rows={versions}
            emptyTitle="暂无历史修订"
            columns={[
              { key: "version", title: "修订号", mono: true, render: (r) => r.version || r.versionId },
              { key: "createdBy", title: "提交人" },
              { key: "createdAt", title: "时间", num: true, render: (r) => formatTime(r.createdAt) },
            ]}
          />
          {versions.length >= 2 ? (
            <DiffViewer
              title="最近两版修订差异"
              before={versions[1].content || ""}
              after={versions[0].content || ""}
            />
          ) : null}
        </div>
      </Drawer>
    </PageCard>
  );
}
