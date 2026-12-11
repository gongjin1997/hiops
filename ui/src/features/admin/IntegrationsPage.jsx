// 平台集成配置与系统设置（P6-15，DESIGN.md 7.10 + P4-13/P4-15/P5-19 单源状态、出站安全、180 天审计保留、K8s 集群集成）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  CodeEditor,
  DataTable,
  Drawer,
  FormField,
  Input,
  PageCard,
  StatusDot,
  Switch,
  Tabs,
  Tag,
  TextArea,
  Toolbar,
  useToast,
} from "../../components";
import { api } from "../../lib/request/client";
import { useQuery } from "../../lib/query";

export default function IntegrationsPage() {
  const toast = useToast();
  const [tab, setTab] = useState("status"); // status | security | salt | runtime | retention | sso
  const [secJson, setSecJson] = useState("");
  const [rtJson, setRtJson] = useState("");
  const [retJson, setRetJson] = useState("");
  const [editKind, setEditKind] = useState("");
  const [editEnabled, setEditEnabled] = useState(true);
  const [editConfig, setEditConfig] = useState("{}");
  const [editSecret, setEditSecret] = useState("");

  const statusQ = useQuery(["sys-int-status"], () => api.get("/system/integrations/status"));
  const secQ = useQuery(["sys-set-sec"], () => api.get("/system/settings/security"), { enabled: tab === "security" });
  const rtQ = useQuery(["sys-set-rt"], () => api.get("/system/settings/runtime"), { enabled: tab === "runtime" });
  const retQ = useQuery(["sys-set-ret"], () => api.get("/system/settings/retention"), { enabled: tab === "retention" });
  const ssoQ = useQuery(["sys-sso"], () => api.get("/system/sso"), { enabled: tab === "sso" });

  const rawIntegrations = statusQ.data?.integrations && typeof statusQ.data.integrations === "object"
    ? statusQ.data.integrations
    : {};
  const statusRows = Object.entries(rawIntegrations)
    .filter(([, v]) => v && typeof v === "object")
    .map(([mapKey, v]) => ({ id: v.key || mapKey, kind: v.key || mapKey, ...v }));

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "status", label: "集成状态总览" },
          { key: "security", label: "安全与出站" },
          { key: "runtime", label: "运行设置" },
          { key: "retention", label: "数据保留" },
          { key: "sso", label: "单点登录" },
        ]}
      />

      {tab === "status" ? (
        <>
          <Toolbar updatedAt={statusQ.updatedAt} onRefresh={statusQ.refetch} />
          <div style={{ padding: "0 24px 12px" }}>
            <Alert tone="info">所有集成卡片状态严格与数据库实际生效配置及最近探活结果同源；凭据仅显示“已设置”。</Alert>
          </div>
          <DataTable
            loading={statusQ.loading}
            error={statusQ.error}
            onRetry={statusQ.refetch}
            rows={statusRows}
            emptyTitle="暂无集成状态"
            columns={[
              { key: "kind", title: "集成项", render: (r) => <span className="name">{r.name || r.kind}</span> },
              { key: "status", title: "当前状态", render: (r) => <StatusDot status={r.status} label={r.statusLabel || r.status} /> },
              { key: "hasCredentials", title: "凭据", render: (r) => <Tag tone={r.hasCredentials ? "success" : "neutral"}>{r.hasCredentials ? "已设置" : "未设置"}</Tag> },
              { key: "lastTestMessage", title: "最近探活说明", render: (r) => r.lastTestMessage || (r.configured ? "已从数据库加载并生效" : "尚未配置") },
              {
                key: "actions",
                title: "操作",
                render: (r) => ["object_store", "software_object_store", "oci_registry", "delivery_storage", "k8s_cluster", "upstream_defaults"].includes(r.kind) ? (
                  <div className="actions">
                    <Button variant="link" onClick={async () => {
                      setEditKind(r.kind);
                      setEditSecret("");
                      try {
                        const detail = await api.get(`/system/integrations/${encodeURIComponent(r.kind)}`);
                        setEditEnabled(detail?.enabled !== false);
                        setEditConfig(JSON.stringify(detail?.config || {}, null, 2));
                      } catch {
                        setEditEnabled(true);
                        setEditConfig("{}");
                      }
                    }}>配置</Button>
                    <Button variant="link" onClick={async () => {
                      try {
                        await api.post(`/system/integrations/${encodeURIComponent(r.kind)}/test`, {});
                        toast.success(`${r.kind} 连接测试通过`);
                        statusQ.refetch();
                      } catch (err) { toast.error(err.message); }
                    }}>测试连接</Button>
                  </div>
                ) : "—",
              },
            ]}
          />
        </>
      ) : null}

      {tab === "security" ? (
        <div className="scroll fill card-pad">
          <div className="form-wide col" style={{ gap: 16 }}>
            <Alert tone="info">审计日志保留天数下限为 180 天（合规要求）；修改出站白名单与脱敏词立即生效并写入平台审计。</Alert>
            <CodeEditor
              language="json"
              value={secJson || JSON.stringify(secQ.data || {}, null, 2)}
              onChange={setSecJson}
            />
            <div>
              <Button variant="primary" onClick={async () => {
                try {
                  await api.put("/system/settings/security", JSON.parse(secJson || JSON.stringify(secQ.data || {})));
                  toast.success("安全与出站设置已保存");
                  secQ.refetch();
                } catch (err) { toast.error(err.message); }
              }}>保存安全设置</Button>
            </div>
          </div>
        </div>
      ) : null}

      {tab === "runtime" ? (
        <div className="scroll fill card-pad">
          <div className="form-wide col" style={{ gap: 16 }}>
            <CodeEditor language="json" value={rtJson || JSON.stringify(rtQ.data || {}, null, 2)} onChange={setRtJson} />
            <div>
              <Button variant="primary" onClick={async () => {
                try {
                  await api.put("/system/settings/runtime", JSON.parse(rtJson || JSON.stringify(rtQ.data || {})));
                  toast.success("运行设置已保存");
                  rtQ.refetch();
                } catch (err) { toast.error(err.message); }
              }}>保存运行设置</Button>
            </div>
          </div>
        </div>
      ) : null}

      {tab === "retention" ? (
        <div className="scroll fill card-pad">
          <div className="form-wide col" style={{ gap: 16 }}>
            <CodeEditor language="json" value={retJson || JSON.stringify(retQ.data || {}, null, 2)} onChange={setRetJson} />
            <div>
              <Button variant="primary" onClick={async () => {
                try {
                  await api.put("/system/settings/retention", JSON.parse(retJson || JSON.stringify(retQ.data || {})));
                  toast.success("数据保留策略已保存");
                  retQ.refetch();
                } catch (err) { toast.error(err.message); }
              }}>保存保留策略</Button>
            </div>
          </div>
        </div>
      ) : null}

      {tab === "sso" ? (
        <div className="scroll fill card-pad">
          <div className="form-wide col" style={{ gap: 16 }}>
            <Alert tone="info">启用 OIDC 或 LDAP 后，登录页将自动展示对应的单点登录入口；客户端密钥与绑定口令只写不读。</Alert>
            <CodeEditor language="json" readOnly value={JSON.stringify(ssoQ.data || {}, null, 2)} />
          </div>
        </div>
      ) : null}
      <Drawer
        open={Boolean(editKind)}
        title={`编辑平台默认集成 · ${editKind}`}
        onClose={() => setEditKind("")}
        footer={(
          <>
            <Button onClick={() => setEditKind("")}>取消</Button>
            <Button variant="primary" onClick={async () => {
              try {
                const credentials = editSecret.trim()
                  ? (editKind === "k8s_cluster" ? { kubeconfig: editSecret.trim() } : { secretKey: editSecret.trim() })
                  : undefined;
                await api.put(`/system/integrations/${encodeURIComponent(editKind)}`, {
                  enabled: editEnabled,
                  config: JSON.parse(editConfig || "{}"),
                  credentials,
                });
                toast.success(`${editKind} 配置已加密保存`);
                setEditKind("");
                statusQ.refetch();
              } catch (err) { toast.error(err.message); }
            }}>保存配置</Button>
          </>
        )}
      >
        <FormField label="启用状态"><Switch checked={editEnabled} onChange={setEditEnabled} label="启用此平台默认集成" /></FormField>
        <FormField label="非密配置（JSON）" required><TextArea rows={10} value={editConfig} onChange={(e) => setEditConfig(e.target.value)} /></FormField>
        <FormField
          label={editKind === "k8s_cluster" ? "Kubeconfig（只写不读，留空保留原值）" : "凭据密钥（只写不读，留空保留原值）"}
          optional
        >
          <Input type="password" value={editSecret} placeholder="留空表示不修改已保存凭据" onChange={(e) => setEditSecret(e.target.value)} />
        </FormField>
      </Drawer>
    </PageCard>
  );
}
