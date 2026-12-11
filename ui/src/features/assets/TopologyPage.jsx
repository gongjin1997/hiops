// 业务拓扑与区域规则（P6-09，DESIGN.md 7.10）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  Tabs,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export default function TopologyPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState("topology"); // topology | rules
  const [nodeOpen, setNodeOpen] = useState(false);
  const [nodeForm, setNodeForm] = useState({ name: "", level: "business", parentId: "" });
  const [ruleOpen, setRuleOpen] = useState(false);
  const [ruleForm, setRuleForm] = useState({ name: "", cidr: "10.0.0.0/8", region: "", securityDomain: "" });

  const topoQ = useQuery(["cmdb-topology", activeEnvId], () => api.get(envPath(activeEnvId, "/cmdb/topology")), { enabled: Boolean(activeEnvId) && tab === "topology" });
  const rulesQ = useQuery(["region-rules", activeEnvId], () => api.get(envPath(activeEnvId, "/region-rules")), { enabled: Boolean(activeEnvId) && tab === "rules" });

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "topology", label: "业务拓扑节点" },
          { key: "rules", label: "区域归类规则" },
        ]}
      />
      {tab === "topology" ? (
        <>
          <Toolbar updatedAt={topoQ.updatedAt} onRefresh={topoQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setNodeOpen(true)}>新建拓扑节点</Button>} />
          <DataTable
            loading={topoQ.loading}
            error={topoQ.error}
            onRetry={topoQ.refetch}
            rows={normalizeList(topoQ.data)}
            emptyTitle="暂无业务拓扑节点"
            columns={[
              { key: "name", title: "节点名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "level", title: "层级", render: (r) => <Tag>{r.level || "module"}</Tag> },
              { key: "parentId", title: "父节点 ID", mono: true },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <Button variant="link" className="danger-text" onClick={async () => {
                    try {
                      await api.del(envPath(activeEnvId, `/cmdb/topology/${encodeURIComponent(r.id)}`));
                      topoQ.refetch();
                      toast.success("已删除拓扑节点");
                    } catch (err) { toast.error(err.message); }
                  }}>删除</Button>
                ),
              },
            ]}
          />
        </>
      ) : (
        <>
          <Toolbar
            updatedAt={rulesQ.updatedAt}
            onRefresh={rulesQ.refetch}
            right={(
              <>
                <Button onClick={async () => {
                  try {
                    const p = await api.post(envPath(activeEnvId, "/region-rules/reclassify/preview"), {});
                    toast.info(`预览命中 ${p?.affectedCount ?? normalizeList(p).length} 台主机`);
                  } catch (err) { toast.error(err.message); }
                }}>预览重归类</Button>
                <Button variant="primary" icon="plus" onClick={() => setRuleOpen(true)}>新建区域规则</Button>
              </>
            )}
          />
          <DataTable
            loading={rulesQ.loading}
            error={rulesQ.error}
            onRetry={rulesQ.refetch}
            rows={normalizeList(rulesQ.data)}
            emptyTitle="暂无区域规则"
            columns={[
              { key: "name", title: "规则名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "cidr", title: "匹配网段 / 规则", mono: true, render: (r) => r.cidr || r.hostnamePattern || "—" },
              { key: "region", title: "目标区域" },
              { key: "securityDomain", title: "目标安全域" },
            ]}
          />
        </>
      )}

      <Modal open={nodeOpen} title="新建业务拓扑节点" onClose={() => setNodeOpen(false)} footer={<><Button onClick={() => setNodeOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/cmdb/topology"), nodeForm);
          toast.success("拓扑节点已创建");
          setNodeOpen(false);
          topoQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="节点名称" required><Input value={nodeForm.name} onChange={(e) => setNodeForm({ ...nodeForm, name: e.target.value })} /></FormField>
        <FormField label="层级"><Input value={nodeForm.level} onChange={(e) => setNodeForm({ ...nodeForm, level: e.target.value })} /></FormField>
        <FormField label="父节点 ID" optional><Input value={nodeForm.parentId} onChange={(e) => setNodeForm({ ...nodeForm, parentId: e.target.value })} /></FormField>
      </Modal>

      <Modal open={ruleOpen} title="新建区域归类规则" onClose={() => setRuleOpen(false)} footer={<><Button onClick={() => setRuleOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/region-rules"), ruleForm);
          toast.success("区域规则已创建");
          setRuleOpen(false);
          rulesQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="规则名称" required><Input value={ruleForm.name} onChange={(e) => setRuleForm({ ...ruleForm, name: e.target.value })} /></FormField>
        <FormField label="匹配网段 CIDR"><Input value={ruleForm.cidr} onChange={(e) => setRuleForm({ ...ruleForm, cidr: e.target.value })} /></FormField>
        <FormField label="目标区域"><Input value={ruleForm.region} onChange={(e) => setRuleForm({ ...ruleForm, region: e.target.value })} /></FormField>
        <FormField label="目标安全域"><Input value={ruleForm.securityDomain} onChange={(e) => setRuleForm({ ...ruleForm, securityDomain: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
