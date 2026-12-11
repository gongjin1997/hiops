// 交付工程列表、交付台账与跨现场回传包（P6-04，DESIGN.md 7.3 / 02-project-list.png，纯第 2 轨 /api/v1）。
import React, { useMemo, useState } from "react";
import {
  Button,
  DataTable,
  FilterSelect,
  Modal,
  PageCard,
  SearchInput,
  StageBar,
  StatusDot,
  Tabs,
  Tag,
  TextArea,
  Toolbar,
  FormField,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { Link, useRouter } from "../../lib/router";
import { formatTime, normalizeList } from "../../lib/format";
import { SCENARIO_META } from "../../lib/status";
import VersionsSitePanel from "./VersionsSitePage";

export default function ProjectsPage() {
  const { activeEnvId, hasPermission } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();
  const base = `/console/env/${encodeURIComponent(activeEnvId || "main")}/delivery/projects`;

  const [tab, setTab] = useState("projects"); // projects | versions | site | ledger
  const [keyword, setKeyword] = useState("");
  const [scenarioFilter, setScenarioFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [importPkgOpen, setImportPkgOpen] = useState(false);
  const [pkgJson, setPkgJson] = useState("");
  const [importBusy, setImportBusy] = useState(false);

  const projectsQ = useQuery(
    ["delivery-projects-v2", activeEnvId],
    () => api.get(envPath(activeEnvId, "/delivery/projects")),
    { enabled: Boolean(activeEnvId) && tab === "projects", pollMs: 15000 },
  );

  const ledgerQ = useQuery(
    ["delivery-ledger", activeEnvId],
    () => api.get(envPath(activeEnvId, "/delivery/ledger")),
    { enabled: Boolean(activeEnvId) && tab === "ledger" },
  );

  const rows = useMemo(() => {
    const list = normalizeList(projectsQ.data);
    const q = keyword.trim().toLowerCase();
    return list.filter((item) => {
      if (scenarioFilter && item.scenario !== scenarioFilter) return false;
      if (statusFilter && item.status !== statusFilter) return false;
      if (q && !`${item.name || ""} ${item.product || ""} ${item.targetVersion || ""} ${item.id || ""}`.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
  }, [projectsQ.data, keyword, scenarioFilter, statusFilter]);

  async function importReturnPackage() {
    if (!pkgJson.trim()) {
      toast.warning("请粘贴交付回传包 JSON 内容");
      return;
    }
    setImportBusy(true);
    try {
      const parsed = JSON.parse(pkgJson);
      await api.post("/system/delivery/return-packages/import", parsed, { idempotent: true });
      toast.success("已验签并导入交付回传包至平台交付台账");
      setImportPkgOpen(false);
      setPkgJson("");
      ledgerQ.refetch();
    } catch (err) {
      toast.error(err.message || "回传包格式错误或验签失败");
    } finally {
      setImportBusy(false);
    }
  }

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "projects", label: "交付工程", count: normalizeList(projectsQ.data).length },
          { key: "versions", label: "产品版本库" },
          { key: "site", label: "现场规划与现网台账" },
          { key: "ledger", label: "交付历史台账" },
        ]}
      />

      {tab === "projects" ? (
        <>
          <Toolbar
            updatedAt={projectsQ.updatedAt}
            onRefresh={projectsQ.refetch}
            refreshing={projectsQ.refreshing}
            hasFilter={Boolean(keyword || scenarioFilter || statusFilter)}
            onReset={() => { setKeyword(""); setScenarioFilter(""); setStatusFilter(""); }}
            left={(
              <>
                <SearchInput value={keyword} onChange={setKeyword} placeholder="工程名称、产品或版本" />
                <FilterSelect
                  label="场景筛选"
                  value={scenarioFilter}
                  onChange={setScenarioFilter}
                  options={[
                    { value: "", label: "全部场景" },
                    ...Object.entries(SCENARIO_META).map(([k, v]) => ({ value: k, label: v.label })),
                  ]}
                />
                <FilterSelect
                  label="状态筛选"
                  value={statusFilter}
                  onChange={setStatusFilter}
                  options={[
                    { value: "", label: "全部状态" },
                    { value: "draft", label: "草稿" },
                    { value: "planned", label: "已规划" },
                    { value: "running", label: "执行中" },
                    { value: "accepted", label: "已验收" },
                    { value: "failed", label: "失败" },
                    { value: "cancelled", label: "已取消" },
                  ]}
                />
              </>
            )}
            right={hasPermission("delivery.project:write") ? (
              <Button variant="primary" icon="plus" onClick={() => navigate(`${base}/new`)}>新建工程</Button>
            ) : null}
          />
          <DataTable
            loading={projectsQ.loading}
            refreshing={projectsQ.refreshing}
            error={projectsQ.error}
            onRetry={projectsQ.refetch}
            rows={rows}
            emptyTitle="暂无交付工程"
            emptyDesc="创建一个第 2 轨交付工程，从产品版本清单到不可变验收报告全链路执行。"
            emptyAction={hasPermission("delivery.project:write") ? (
              <Button variant="primary" icon="plus" onClick={() => navigate(`${base}/new`)}>新建工程</Button>
            ) : null}
            columns={[
              {
                key: "name",
                title: "工程名称",
                render: (r) => (
                  <Link to={`${base}/${encodeURIComponent(r.id)}`} className="name">
                    {r.name}
                  </Link>
                ),
              },
              { key: "scenario", title: "场景", render: (r) => <Tag>{SCENARIO_META[r.scenario]?.label || r.scenario}</Tag> },
              { key: "product", title: "产品与版本", mono: true, render: (r) => `${r.product || "—"} ${r.targetVersion || ""}`.trim() },
              {
                key: "stage",
                title: "阶段",
                render: (r) => {
                  const stages = SCENARIO_META[r.scenario]?.stages || 4;
                  const done = r.status === "accepted" ? stages : r.status === "running" ? 2 : r.planDigest ? 1 : 0;
                  return <StageBar total={stages} completed={done} failed={r.status === "failed"} currentLabel={r.currentStep || ""} />;
                },
              },
              { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
              { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt || r.createdAt) },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Link to={`${base}/${encodeURIComponent(r.id)}`} className="btn link">查看</Link>
                    {r.acceptanceReportId ? (
                      <a
                        className="btn link"
                        href={api.downloadUrl(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(r.id)}/acceptance-report`), { format: "pdf" })}
                        target="_blank"
                        rel="noreferrer"
                      >
                        验收报告
                      </a>
                    ) : null}
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : null}

      {tab === "versions" ? <VersionsSitePanel mode="versions" /> : null}
      {tab === "site" ? <VersionsSitePanel mode="site" /> : null}

      {tab === "ledger" ? (
        <>
          <Toolbar
            updatedAt={ledgerQ.updatedAt}
            onRefresh={ledgerQ.refetch}
            right={<Button icon="upload" onClick={() => setImportPkgOpen(true)}>导入交付回传包</Button>}
          />
          <DataTable
            loading={ledgerQ.loading}
            error={ledgerQ.error}
            onRetry={ledgerQ.refetch}
            rows={normalizeList(ledgerQ.data)}
            emptyTitle="暂无交付台账记录"
            columns={[
              { key: "product", title: "产品", render: (r) => <span className="name">{r.product}</span> },
              { key: "version", title: "版本", mono: true },
              { key: "scenario", title: "场景", render: (r) => <Tag>{SCENARIO_META[r.scenario]?.label || r.scenario}</Tag> },
              { key: "acceptedBy", title: "验收人" },
              { key: "signedBy", title: "客户签收" },
              { key: "createdAt", title: "验收时间", num: true, render: (r) => formatTime(r.createdAt || r.acceptedAt) },
            ]}
          />
        </>
      ) : null}

      <Modal
        open={importPkgOpen}
        size="lg"
        title="导入跨现场交付回传包"
        busy={importBusy}
        onClose={() => setImportPkgOpen(false)}
        footer={(
          <>
            <Button onClick={() => setImportPkgOpen(false)} disabled={importBusy}>取消</Button>
            <Button variant="primary" loading={importBusy} onClick={importReturnPackage}>验签并导入</Button>
          </>
        )}
      >
        <FormField label="回传包 JSON 内容" required help="平台将核验回传包 SHA-256 完整性摘要，篡改任意字段均会被拒绝。">
          <TextArea
            rows={10}
            value={pkgJson}
            placeholder='{"formatVersion":1,"packageDigest":"..."}'
            onChange={(e) => setPkgJson(e.target.value)}
          />
        </FormField>
      </Modal>
    </PageCard>
  );
}
