// 部署模板与运行组列表（P6-08，DESIGN.md 7.4 / 06-templates.png + P5-04 版本模板只读与另存为、运行组编排图与组合执行）。
import React, { useMemo, useState } from "react";
import {
  Button,
  DagGraph,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  SearchInput,
  Tabs,
  Tag,
  TextArea,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { Link, useRouter } from "../../lib/router";
import { formatTime, normalizeList } from "../../lib/format";

export default function TemplatesPage() {
  const { activeEnvId } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();
  const base = `/console/env/${encodeURIComponent(activeEnvId || "main")}/apps/templates`;

  const [tab, setTab] = useState("templates"); // templates | run-groups
  const [keyword, setKeyword] = useState("");
  const [importOpen, setImportOpen] = useState(false);
  const [importJson, setImportJson] = useState("");
  const [saveAsTarget, setSaveAsTarget] = useState(null);
  const [saveAsName, setSaveAsName] = useState("");
  const [groupOpen, setGroupOpen] = useState(false);
  const [groupName, setGroupName] = useState("");
  const [groupMembers, setGroupMembers] = useState("");
  const [graphData, setGraphData] = useState(null);

  const tplQ = useQuery(
    ["deploy-templates", activeEnvId],
    () => api.get(envPath(activeEnvId, "/deploy/templates")),
    { enabled: Boolean(activeEnvId) },
  );
  const rgQ = useQuery(
    ["deploy-run-groups", activeEnvId],
    () => api.get(envPath(activeEnvId, "/deploy/run-groups")),
    { enabled: Boolean(activeEnvId) && tab === "run-groups" },
  );

  const templates = useMemo(() => {
    const q = keyword.trim().toLowerCase();
    return normalizeList(tplQ.data).filter((t) => !q || `${t.name || ""} ${t.version || ""}`.toLowerCase().includes(q));
  }, [tplQ.data, keyword]);

  async function importTemplate() {
    try {
      const payload = JSON.parse(importJson);
      await api.post(envPath(activeEnvId, "/deploy/templates/import"), payload);
      toast.success("模板已导入");
      setImportOpen(false);
      setImportJson("");
      tplQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function saveAsLocal() {
    if (!saveAsTarget || !saveAsName.trim()) {
      toast.warning("请输入新模板名称");
      return;
    }
    try {
      const created = await api.post(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(saveAsTarget.id)}/save-as`), {
        name: saveAsName.trim(),
      });
      toast.success("已另存为可编辑的环境本地模板");
      setSaveAsTarget(null);
      setSaveAsName("");
      tplQ.refetch();
      if (created?.id) navigate(`${base}/${encodeURIComponent(created.id)}/edit`);
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function createRunGroup() {
    if (!groupName.trim()) {
      toast.warning("请填写运行组名称");
      return;
    }
    try {
      const ids = groupMembers.split(/[,\s]+/).map((s) => s.trim()).filter(Boolean);
      await api.post(envPath(activeEnvId, "/deploy/run-groups"), {
        name: groupName.trim(),
        members: ids.map((id, i) => ({ key: `m-${i + 1}`, templateId: id })),
      });
      toast.success("运行组已创建");
      setGroupOpen(false);
      setGroupName("");
      setGroupMembers("");
      rgQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "templates", label: "部署模板", count: normalizeList(tplQ.data).length },
          { key: "run-groups", label: "运行组", count: normalizeList(rgQ.data).length },
        ]}
      />

      {tab === "templates" ? (
        <>
          <Toolbar
            updatedAt={tplQ.updatedAt}
            onRefresh={tplQ.refetch}
            hasFilter={Boolean(keyword)}
            onReset={() => setKeyword("")}
            left={<SearchInput value={keyword} onChange={setKeyword} placeholder="搜索模板名称或版本" />}
            right={(
              <>
                <Button icon="upload" onClick={() => setImportOpen(true)}>导入模板</Button>
                <Button variant="primary" icon="plus" onClick={() => navigate(`${base}/new`)}>新建模板</Button>
              </>
            )}
          />
          <DataTable
            loading={tplQ.loading}
            error={tplQ.error}
            onRetry={tplQ.refetch}
            rows={templates}
            emptyTitle="暂无部署模板"
            emptyAction={<Button variant="primary" icon="plus" onClick={() => navigate(`${base}/new`)}>新建模板</Button>}
            columns={[
              {
                key: "name",
                title: "模板名称",
                render: (r) => (
                  <Link to={`${base}/${encodeURIComponent(r.id)}/edit`} className="name">
                    {r.name}
                  </Link>
                ),
              },
              { key: "version", title: "当前版本", mono: true, render: (r) => r.version || "1.0.0" },
              {
                key: "source",
                title: "来源属性",
                render: (r) => (r.readOnly || r.sourceVersionId ? <Tag tone="info" icon="lock">版本只读</Tag> : <Tag>环境本地</Tag>),
              },
              { key: "description", title: "说明" },
              { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Link to={`${base}/${encodeURIComponent(r.id)}/edit`} className="btn link">{r.readOnly ? "查看" : "编辑"}</Link>
                    {r.readOnly || r.sourceVersionId ? (
                      <Button variant="link" onClick={() => { setSaveAsTarget(r); setSaveAsName(`${r.name}-local`); }}>另存为本地</Button>
                    ) : null}
                    <Button
                      variant="link"
                      onClick={async () => {
                        try {
                          const g = await api.get(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(r.id)}/graph`));
                          setGraphData({ title: r.name, data: g });
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      编排图
                    </Button>
                    <a className="btn link" href={api.downloadUrl(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(r.id)}/export`))} target="_blank" rel="noreferrer">导出</a>
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : (
        <>
          <Toolbar
            updatedAt={rgQ.updatedAt}
            onRefresh={rgQ.refetch}
            right={<Button variant="primary" icon="plus" onClick={() => setGroupOpen(true)}>新建运行组</Button>}
          />
          <DataTable
            loading={rgQ.loading}
            error={rgQ.error}
            onRetry={rgQ.refetch}
            rows={normalizeList(rgQ.data)}
            emptyTitle="暂无运行组"
            columns={[
              { key: "name", title: "运行组名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "version", title: "版本", mono: true, render: (r) => r.version || "1.0.0" },
              { key: "members", title: "成员数", num: true, render: (r) => Array.isArray(r.members) ? r.members.length : 0 },
              { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Button
                      variant="link"
                      onClick={async () => {
                        try {
                          const g = await api.get(envPath(activeEnvId, `/deploy/run-groups/${encodeURIComponent(r.id)}/graph`));
                          setGraphData({ title: r.name, data: g });
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      编排图
                    </Button>
                    <Button
                      variant="link"
                      onClick={async () => {
                        try {
                          await api.post(envPath(activeEnvId, `/deploy/run-groups/${encodeURIComponent(r.id)}/execute`), {}, { idempotent: true });
                          toast.success("已作为执行内核组合运行发起");
                          navigate(`/console/env/${encodeURIComponent(activeEnvId)}/apps/stacks`);
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      执行运行组
                    </Button>
                  </div>
                ),
              },
            ]}
          />
        </>
      )}

      <Modal open={importOpen} size="lg" title="导入部署模板" onClose={() => setImportOpen(false)} footer={<><Button onClick={() => setImportOpen(false)}>取消</Button><Button variant="primary" onClick={importTemplate}>导入</Button></>}>
        <FormField label="模板导出 JSON" required><TextArea rows={10} value={importJson} onChange={(e) => setImportJson(e.target.value)} /></FormField>
      </Modal>

      <Modal open={Boolean(saveAsTarget)} size="sm" title="另存为环境本地模板" onClose={() => setSaveAsTarget(null)} footer={<><Button onClick={() => setSaveAsTarget(null)}>取消</Button><Button variant="primary" onClick={saveAsLocal}>另存为</Button></>}>
        <FormField label="新模板名称" required help="版本归属模板为只读，另存为本地副本后可自由编辑。">
          <Input value={saveAsName} onChange={(e) => setSaveAsName(e.target.value)} />
        </FormField>
      </Modal>

      <Modal open={groupOpen} title="新建运行组" onClose={() => setGroupOpen(false)} footer={<><Button onClick={() => setGroupOpen(false)}>取消</Button><Button variant="primary" onClick={createRunGroup}>创建</Button></>}>
        <FormField label="运行组名称" required><Input value={groupName} onChange={(e) => setGroupName(e.target.value)} /></FormField>
        <FormField label="成员模板 ID（逗号分隔）" required><Input value={groupMembers} placeholder="tpl-1, tpl-2" onChange={(e) => setGroupMembers(e.target.value)} /></FormField>
      </Modal>

      <Modal open={Boolean(graphData)} size="xl" title={`编排图 · ${graphData?.title || ""}`} onClose={() => setGraphData(null)}>
        {graphData ? (
          <div style={{ height: 420, display: "flex", flexDirection: "column" }}>
            <DagGraph
              columns={graphData.data?.columns || [{ id: "main", name: graphData.title, nodes: graphData.data?.nodes || [] }]}
              edges={graphData.data?.edges || []}
            />
          </div>
        ) : null}
      </Modal>
    </PageCard>
  );
}
