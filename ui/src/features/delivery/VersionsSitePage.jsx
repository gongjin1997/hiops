// 产品版本库（P5-16）与现场规划、预检、现网台账（P5-17）子视图。
import React, { useState } from "react";
import {
  Alert,
  Button,
  CodeViewer,
  CopyText,
  DataTable,
  Drawer,
  FormField,
  Modal,
  StatusDot,
  Tag,
  TextArea,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function VersionsSitePanel({ mode = "versions" }) {
  const { activeEnvId } = useAuth();
  const toast = useToast();

  // 版本库
  const [importOpen, setImportOpen] = useState(false);
  const [manifestYaml, setManifestYaml] = useState("");
  const [scriptsDrawer, setScriptsDrawer] = useState(null);
  const [diffModal, setDiffModal] = useState(null);

  // 现场规划 / 预检 / 台账
  const [planDrawer, setPlanDrawer] = useState(false);
  const [planJson, setPlanJson] = useState('{"product":"sample-erp","bindings":[],"params":{}}');
  const [waiveTarget, setWaiveTarget] = useState(null);
  const [waiveReason, setWaiveReason] = useState("");
  const [driftResult, setDriftResult] = useState(null);

  const versionsQ = useQuery(
    ["product-versions", activeEnvId],
    () => api.get(envPath(activeEnvId, "/product-versions")),
    { enabled: Boolean(activeEnvId) && mode === "versions" },
  );
  const versionScriptsQ = useQuery(
    ["version-scripts", activeEnvId, scriptsDrawer?.id],
    () => api.get(envPath(activeEnvId, `/product-versions/${encodeURIComponent(scriptsDrawer.id)}/scripts`)),
    { enabled: Boolean(activeEnvId && scriptsDrawer?.id) },
  );

  const precheckQ = useQuery(
    ["site-precheck-latest", activeEnvId],
    () => api.get(envPath(activeEnvId, "/site/prechecks/latest")).catch(() => null),
    { enabled: Boolean(activeEnvId) && mode === "site" },
  );
  const inventoryQ = useQuery(
    ["site-inventory", activeEnvId],
    () => api.get(envPath(activeEnvId, "/site/inventory")),
    { enabled: Boolean(activeEnvId) && mode === "site" },
  );

  async function importVersion() {
    try {
      await api.post("/system/product-versions/import", { manifestYaml }, { idempotent: true });
      toast.success("产品版本已引入平台版本库");
      setImportOpen(false);
      setManifestYaml("");
      versionsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function approveAllScripts(ver) {
    try {
      const scripts = normalizeList(versionScriptsQ.data);
      const ids = scripts.map((s) => s.id || s.scriptKey).filter(Boolean);
      await api.post(envPath(activeEnvId, `/product-versions/${encodeURIComponent(ver.id)}/scripts/approve`), {
        decision: "approved",
        scriptIds: ids,
        comment: "批量核验通过",
      });
      toast.success("已批量批准该版本脚本");
      versionScriptsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function saveSitePlan() {
    try {
      const payload = JSON.parse(planJson);
      await api.put(envPath(activeEnvId, "/site/plan"), payload);
      toast.success("现场部署规划已保存并校验通过");
      setPlanDrawer(false);
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runPrecheck() {
    try {
      await api.post(envPath(activeEnvId, "/site/prechecks"), {}, { idempotent: true });
      toast.success("现场预检已完成");
      precheckQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function submitWaive() {
    if (!waiveTarget || !waiveReason.trim()) {
      toast.warning("请填写豁免理由");
      return;
    }
    try {
      await api.post(
        envPath(activeEnvId, `/site/prechecks/${encodeURIComponent(precheckQ.data.id)}/items/${encodeURIComponent(waiveTarget.id)}/waive`),
        { reason: waiveReason.trim() },
      );
      toast.success("已豁免该预检项并写入审计");
      setWaiveTarget(null);
      setWaiveReason("");
      precheckQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runDriftCheck() {
    try {
      const res = await api.post(envPath(activeEnvId, "/site/inventory/drift-check"), {});
      setDriftResult(res);
      toast.success("现网漂移检查已完成");
    } catch (err) {
      toast.error(err.message);
    }
  }

  if (mode === "versions") {
    const versions = normalizeList(versionsQ.data);
    return (
      <>
        <Toolbar
          updatedAt={versionsQ.updatedAt}
          onRefresh={versionsQ.refetch}
          right={(
            <>
              {versions.length >= 2 ? (
                <Button onClick={async () => {
                  try {
                    const d = await api.get("/system/product-versions/diff", { query: { from: versions[1].id, to: versions[0].id } });
                    setDiffModal(d);
                  } catch (err) { toast.error(err.message); }
                }}
                >
                  对比最近两版差异
                </Button>
              ) : null}
              <Button variant="primary" icon="upload" onClick={() => setImportOpen(true)}>引入清单 v2 版本</Button>
            </>
          )}
        />
        <DataTable
          loading={versionsQ.loading}
          error={versionsQ.error}
          onRetry={versionsQ.refetch}
          rows={versions}
          emptyTitle="暂无产品版本"
          emptyDesc="引入清单第 2 版产品包后，所有环境共享只读版本定义。"
          columns={[
            { key: "product", title: "产品", render: (r) => <span className="name">{r.product}</span> },
            { key: "version", title: "版本号", mono: true },
            { key: "scope", title: "范围", render: (r) => <Tag tone={r.scope === "platform" ? "info" : "neutral"}>{r.scope === "platform" ? "平台共享" : "环境本地"}</Tag> },
            { key: "manifestSha256", title: "清单 SHA-256", render: (r) => <CopyText text={r.manifestSha256} truncate /> },
            { key: "signedVerified", title: "签名验签", render: (r) => <Tag tone={r.signedVerified ? "success" : "neutral"}>{r.signedVerified ? "Ed25519 已验签" : "仅 SHA-256"}</Tag> },
            { key: "createdAt", title: "引入时间", num: true, render: (r) => formatTime(r.createdAt) },
            {
              key: "actions",
              title: "操作",
              render: (r) => (
                <Button variant="link" onClick={() => setScriptsDrawer(r)}>脚本审批</Button>
              ),
            },
          ]}
        />

        <Modal
          open={importOpen}
          size="lg"
          title="引入产品版本（清单第 2 版）"
          onClose={() => setImportOpen(false)}
          footer={(
            <>
              <Button onClick={() => setImportOpen(false)}>取消</Button>
              <Button variant="primary" onClick={importVersion}>校验并引入</Button>
            </>
          )}
        >
          <FormField label="Manifest v2 YAML" required help="将校验 DAG 无环、参数定义完整性及制品 SHA-256 摘要。">
            <TextArea rows={12} value={manifestYaml} placeholder="formatVersion: 2\nproduct: sample-erp\nversion: 1.0.0" onChange={(e) => setManifestYaml(e.target.value)} />
          </FormField>
        </Modal>

        <Drawer
          open={Boolean(scriptsDrawer)}
          title={`版本脚本审批 · ${scriptsDrawer?.product || ""} ${scriptsDrawer?.version || ""}`}
          onClose={() => setScriptsDrawer(null)}
          footer={scriptsDrawer ? (
            <>
              <Button onClick={() => setScriptsDrawer(null)}>关闭</Button>
              <Button variant="primary" onClick={() => approveAllScripts(scriptsDrawer)}>批量批准脚本</Button>
            </>
          ) : null}
        >
          <DataTable
            loading={versionScriptsQ.loading}
            rows={normalizeList(versionScriptsQ.data)}
            emptyTitle="该版本未包含需审批脚本"
            columns={[
              { key: "name", title: "脚本", render: (r) => <span className="name">{r.name || r.scriptKey}</span> },
              { key: "sha256", title: "SHA-256", render: (r) => <CopyText text={r.sha256} truncate /> },
              { key: "status", title: "审批状态", render: (r) => <StatusDot status={r.status || r.approvalStatus} /> },
            ]}
          />
        </Drawer>

        <Modal open={Boolean(diffModal)} size="lg" title="产品版本差异对比" onClose={() => setDiffModal(null)}>
          <CodeViewer language="json" code={JSON.stringify(diffModal || {}, null, 2)} />
        </Modal>
      </>
    );
  }

  const precheckItems = normalizeList(precheckQ.data?.items);
  const inventoryRows = normalizeList(inventoryQ.data);

  return (
    <div className="scroll fill card-pad">
      <div className="col" style={{ gap: 20 }}>
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
          <Button variant="primary" onClick={() => setPlanDrawer(true)}>编辑部署规划</Button>
          <Button onClick={runPrecheck}>执行现场预检</Button>
          <Button onClick={runDriftCheck}>现网漂移检查</Button>
          <Button
            onClick={async () => {
              try {
                await api.post(envPath(activeEnvId, "/site/inventory/bootstrap-inferred"), {});
                toast.success("已按历史记录推断存量现网台账");
                inventoryQ.refetch();
              } catch (err) { toast.error(err.message); }
            }}
          >
            推断存量台账
          </Button>
        </div>

        {precheckQ.data ? (
          <Alert tone={precheckQ.data.gateSatisfied ? "success" : "warning"} title={`最近预检状态：${precheckQ.data.status}`}>
            通过 {precheckQ.data.passedCount || 0} 项 · 失败 {precheckQ.data.failedCount || 0} 项 · 豁免 {precheckQ.data.waivedCount || 0} 项
          </Alert>
        ) : null}

        {precheckItems.length > 0 ? (
          <div className="card stack">
            <DataTable
              compact
              inset
              rows={precheckItems}
              columns={[
                { key: "checkKind", title: "检查项", render: (r) => <Tag>{r.checkKind || r.kind}</Tag> },
                { key: "target", title: "目标主机 / 集群", mono: true },
                { key: "message", title: "诊断说明" },
                { key: "status", title: "结果", render: (r) => <StatusDot status={r.status} /> },
                {
                  key: "actions",
                  title: "操作",
                  render: (r) => r.status === "failed" ? (
                    <Button variant="link" onClick={() => setWaiveTarget(r)}>豁免</Button>
                  ) : "—",
                },
              ]}
            />
          </div>
        ) : null}

        <div>
          <h3 className="form-section" style={{ marginTop: 0 }}>现网台账（服务实例 × 版本 × 运行规格）</h3>
          <div className="card stack">
            <DataTable
              compact
              inset
              loading={inventoryQ.loading}
              error={inventoryQ.error}
              onRetry={inventoryQ.refetch}
              rows={inventoryRows}
              emptyTitle="暂无现网台账记录"
              emptyDesc="完成一次交付部署后，平台会自动登记每个服务实例的版本与规格。"
              columns={[
                { key: "serviceName", title: "服务", render: (r) => <span className="name">{r.serviceName}</span> },
                { key: "targetKey", title: "主机 / 工作负载", mono: true },
                { key: "version", title: "现网版本", mono: true },
                { key: "previousVersion", title: "上一版本（可回滚）", mono: true },
                { key: "runningReplicas", title: "运行副本", num: true },
                { key: "sourceStatus", title: "来源可信度", render: (r) => <StatusDot status={r.sourceStatus} /> },
              ]}
            />
          </div>
        </div>

        {driftResult ? (
          <CodeViewer language="json" code={JSON.stringify(driftResult, null, 2)} />
        ) : null}
      </div>

      <Drawer
        open={planDrawer}
        title="编辑现场部署规划"
        onClose={() => setPlanDrawer(false)}
        footer={(
          <>
            <Button onClick={() => setPlanDrawer(false)}>取消</Button>
            <Button variant="primary" onClick={saveSitePlan}>保存并校验规划</Button>
          </>
        )}
      >
        <FormField label="部署规划 JSON（服务→主机/实例数/规格/参数）" required>
          <TextArea rows={16} value={planJson} onChange={(e) => setPlanJson(e.target.value)} />
        </FormField>
      </Drawer>

      <Modal
        open={Boolean(waiveTarget)}
        title="豁免预检失败项"
        onClose={() => setWaiveTarget(null)}
        footer={(
          <>
            <Button onClick={() => setWaiveTarget(null)}>取消</Button>
            <Button variant="primary" onClick={submitWaive}>确认豁免</Button>
          </>
        )}
      >
        <FormField label="豁免理由" required>
          <TextArea value={waiveReason} placeholder="请说明风险评估与豁免依据" onChange={(e) => setWaiveReason(e.target.value)} />
        </FormField>
      </Modal>
    </div>
  );
}
