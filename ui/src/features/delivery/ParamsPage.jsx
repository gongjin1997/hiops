// 工程参数（P6-04，DESIGN.md 7.10：环境参数、服务参数、规格参数、证书与到期提醒、参数历史）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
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

export default function ParamsPage({ initialTab = "environment" }) {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState(initialTab); // environment | service | spec | certs | history
  const [certModal, setCertModal] = useState(false);
  const [certName, setCertName] = useState("");
  const [certExpiry, setCertExpiry] = useState("");

  const planQ = useQuery(
    ["site-plan-params", activeEnvId],
    () => api.get(envPath(activeEnvId, "/site/plan")).catch(() => ({})),
    { enabled: Boolean(activeEnvId) && (tab === "environment" || tab === "service") },
  );
  const specsQ = useQuery(
    ["site-running-specs", activeEnvId],
    () => api.get(envPath(activeEnvId, "/site/inventory/running-specs")).catch(() => []),
    { enabled: Boolean(activeEnvId) && tab === "spec" },
  );
  const certsQ = useQuery(
    ["site-certs", activeEnvId],
    () => api.get(envPath(activeEnvId, "/site/certificates")).catch(() => []),
    { enabled: Boolean(activeEnvId) && tab === "certs" },
  );
  const configItemsQ = useQuery(
    ["delivery-config-items", activeEnvId],
    () => api.get(envPath(activeEnvId, "/config-center/items")).catch(() => []),
    { enabled: Boolean(activeEnvId) && (tab === "environment" || tab === "history") },
  );

  async function addCertificate() {
    if (!certName.trim() || !certExpiry) {
      toast.warning("请填写证书名称与到期时间");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/site/certificates"), {
        name: certName.trim(),
        expiresAt: new Date(certExpiry).toISOString(),
      });
      toast.success("证书已登记");
      setCertModal(false);
      setCertName("");
      setCertExpiry("");
      certsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  const paramRows = Object.entries(planQ.data?.params || {}).map(([k, v]) => ({
    id: k,
    key: k,
    value: typeof v === "object" ? JSON.stringify(v) : String(v),
    scope: "现场规划",
  }));

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "environment", label: "环境参数" },
          { key: "service", label: "服务参数" },
          { key: "spec", label: "规格参数" },
          { key: "certs", label: "证书管理" },
          { key: "history", label: "参数历史" },
        ]}
      />

      {tab === "environment" || tab === "service" ? (
        <>
          <Toolbar updatedAt={planQ.updatedAt} onRefresh={() => { planQ.refetch(); configItemsQ.refetch(); }} />
          <DataTable
            loading={planQ.loading}
            rows={paramRows.length > 0 ? paramRows : normalizeList(configItemsQ.data)}
            emptyTitle="暂无工程参数"
            emptyDesc="在现场规划或配置中心录入环境与服务参数，加密参数默认脱敏显示。"
            columns={[
              { key: "key", title: "参数名", mono: true },
              { key: "value", title: "当前值", mono: true, render: (r) => (r.sensitive ? "已设置" : r.value ?? "—") },
              { key: "scope", title: "来源", render: (r) => <Tag>{r.scope || r.labelName || "配置中心"}</Tag> },
              { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
            ]}
          />
        </>
      ) : null}

      {tab === "spec" ? (
        <>
          <Toolbar updatedAt={specsQ.updatedAt} onRefresh={specsQ.refetch} />
          <DataTable
            loading={specsQ.loading}
            rows={normalizeList(specsQ.data)}
            emptyTitle="暂无运行中规格数据"
            emptyDesc="部署完成并同步现网台账或 K8s 集群后，此处展示实测运行副本与资源规格。"
            columns={[
              { key: "serviceName", title: "服务", render: (r) => <span className="name">{r.serviceName}</span> },
              { key: "targetKey", title: "主机 / 工作负载", mono: true },
              { key: "runningReplicas", title: "运行实例数", num: true },
              { key: "runningSpec", title: "运行规格", mono: true, render: (r) => JSON.stringify(r.runningSpec || {}) },
              { key: "sourceStatus", title: "来源状态", render: (r) => <StatusDot status={r.sourceStatus} /> },
            ]}
          />
        </>
      ) : null}

      {tab === "certs" ? (
        <>
          <Toolbar
            updatedAt={certsQ.updatedAt}
            onRefresh={certsQ.refetch}
            right={<Button variant="primary" icon="plus" onClick={() => setCertModal(true)}>登记证书</Button>}
          />
          <DataTable
            loading={certsQ.loading}
            rows={normalizeList(certsQ.data)}
            emptyTitle="暂无登记证书"
            columns={[
              { key: "name", title: "证书名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "expiresAt", title: "有效期至", num: true, render: (r) => formatTime(r.expiresAt) },
              {
                key: "state",
                title: "到期状态",
                render: (r) => {
                  const days = r.expiresAt ? Math.floor((new Date(r.expiresAt).getTime() - Date.now()) / 86400000) : 999;
                  if (days < 0) return <StatusDot tone="error" label="已过期" />;
                  if (days <= 30) return <StatusDot tone="warning" label={`${days} 天内到期`} />;
                  return <StatusDot tone="success" label="有效" />;
                },
              },
            ]}
          />
        </>
      ) : null}

      {tab === "history" ? (
        <DataTable
          loading={configItemsQ.loading}
          rows={normalizeList(configItemsQ.data)}
          emptyTitle="暂无参数变更历史"
          columns={[
            { key: "key", title: "参数键", mono: true },
            { key: "description", title: "说明" },
            { key: "updatedAt", title: "最近修订时间", num: true, render: (r) => formatTime(r.updatedAt) },
          ]}
        />
      ) : null}

      <Modal
        open={certModal}
        title="登记环境证书"
        onClose={() => setCertModal(false)}
        footer={(
          <>
            <Button onClick={() => setCertModal(false)}>取消</Button>
            <Button variant="primary" onClick={addCertificate}>保存</Button>
          </>
        )}
      >
        <FormField label="证书名称" required>
          <Input value={certName} placeholder="例如：gateway-tls" onChange={(e) => setCertName(e.target.value)} />
        </FormField>
        <FormField label="到期日期" required>
          <Input type="date" value={certExpiry} onChange={(e) => setCertExpiry(e.target.value)} />
        </FormField>
      </Modal>
    </PageCard>
  );
}
