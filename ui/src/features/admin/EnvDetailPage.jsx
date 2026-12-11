// 环境详情 P3 分区页（P6-15，DESIGN.md 7.7 / 12-env-members.png：基本信息、成员、收窄策略、高危审批、部署目标、应用、连接配置、接口调用规则、交付文件）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  DataTable,
  Descriptions,
  EnvTag,
  FormField,
  Input,
  Modal,
  ObjectPanel,
  Select,
  SplitCard,
  StatusDot,
  Switch,
  Tag,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useQuery } from "../../lib/query";
import { useRouter } from "../../lib/router";
import { normalizeList } from "../../lib/format";

const NAV_SECTIONS = [
  { group: "", items: [{ key: "basic", label: "基本信息" }] },
  { group: "成员与权限", items: [{ key: "members", label: "成员与绑定" }, { key: "policies", label: "收窄策略" }] },
  { group: "安全", items: [{ key: "risk", label: "高危操作策略" }, { key: "api-rules", label: "接口调用规则" }] },
  { group: "发布与资源", items: [{ key: "targets", label: "部署目标与应用" }, { key: "integrations", label: "存储 / 仓库 / K8s" }, { key: "files", label: "交付文件" }] },
];

export default function EnvDetailPage({ envId, section = "members" }) {
  const { navigate } = useRouter();
  const toast = useToast();
  const [addMemberOpen, setAddMemberOpen] = useState(false);
  const [memberForm, setMemberForm] = useState({ subjectId: "", roleId: "env_operator" });
  const [ruleOpen, setRuleOpen] = useState(false);
  const [ruleForm, setRuleForm] = useState({ appId: "", urlPrefix: "https://", authType: "none" });
  const [intKind, setIntKind] = useState("k8s_cluster");
  const [intConfigJson, setIntConfigJson] = useState('{"namespace":"default"}');
  const [intSecret, setIntSecret] = useState("");

  const envQ = useQuery(["sys-env", envId], () => api.get(`/system/environments/${encodeURIComponent(envId)}`), { enabled: Boolean(envId) });
  const membersQ = useQuery(["sys-env-members", envId], () => api.get(envPath(envId, "/bindings")), { enabled: Boolean(envId) && section === "members" });
  const policiesQ = useQuery(["sys-env-policies", envId], () => api.get(envPath(envId, "/policies")), { enabled: Boolean(envId) && section === "policies" });
  const riskQ = useQuery(["sys-env-risk", envId], () => api.get(envPath(envId, "/approval-policies")), { enabled: Boolean(envId) && section === "risk" });
  const apiRulesQ = useQuery(["sys-env-api-rules", envId], () => api.get(envPath(envId, "/api-call-rules")), { enabled: Boolean(envId) && section === "api-rules" });
  const settingsQ = useQuery(["sys-env-settings", envId], () => api.get(envPath(envId, "/settings")), { enabled: Boolean(envId) && (section === "targets" || section === "basic") });
  const integrationsQ = useQuery(["sys-env-integrations", envId], () => api.get(envPath(envId, "/integrations")), { enabled: Boolean(envId) && section === "integrations" });
  const filesQ = useQuery(["sys-env-files", envId], () => api.get(`/system/environments/${encodeURIComponent(envId)}/delivery-files`), { enabled: Boolean(envId) && section === "files" });

  const env = envQ.data || { id: envId, name: envId, class: "custom" };

  return (
    <SplitCard>
      <div className="pane pane-left">
        <ObjectPanel
          title={env.name || envId}
          badges={<EnvTag envClass={env.class || "custom"} />}
          facts={[
            { label: "环境标识", value: env.id || envId, mono: true },
            { label: "说明", value: env.description || "—" },
          ]}
        />
        <nav className="subnav scroll fill" aria-label="环境配置分区">
          {NAV_SECTIONS.map((grp, gIdx) => (
            <React.Fragment key={gIdx}>
              {grp.group ? <div className="grp">{grp.group}</div> : null}
              {grp.items.map((it) => (
                <button
                  key={it.key}
                  type="button"
                  className={section === it.key ? "is-on" : ""}
                  onClick={() => navigate(`/console/admin/environments/${encodeURIComponent(envId)}/${it.key}`)}
                >
                  {it.label}
                </button>
              ))}
            </React.Fragment>
          ))}
        </nav>
      </div>

      <div className="pane fill">
        <div className="step-head line">
          <h2 className="title">
            {NAV_SECTIONS.flatMap((g) => g.items).find((i) => i.key === section)?.label || "成员与绑定"}
          </h2>
          {section === "members" ? <div className="extra"><Button variant="primary" icon="plus" onClick={() => setAddMemberOpen(true)}>添加成员绑定</Button></div> : null}
          {section === "api-rules" ? <div className="extra"><Button variant="primary" icon="plus" onClick={() => setRuleOpen(true)}>新建接口规则</Button></div> : null}
        </div>

        <div className="scroll fill card-pad">
          {section === "basic" ? (
            <Descriptions
              cols={2}
              items={[
                { label: "环境名称", value: env.name },
                { label: "环境标识", value: env.id, mono: true },
                { label: "类型", value: <EnvTag envClass={env.class || "custom"} /> },
                { label: "变更需审批", value: env.changeApprovalRequired ? "是" : "否" },
                { label: "默认目标受保护", value: env.defaultTargetProtected ? "是" : "否" },
                { label: "说明", value: env.description || "—" },
              ]}
            />
          ) : null}

          {section === "members" ? (
            <DataTable
              loading={membersQ.loading}
              error={membersQ.error}
              onRetry={membersQ.refetch}
              rows={normalizeList(membersQ.data)}
              emptyTitle="暂无环境角色绑定"
              columns={[
                { key: "subjectName", title: "主体", render: (r) => `${r.subjectName || r.subjectId} (${r.subjectType || "user"})` },
                { key: "roleName", title: "角色", render: (r) => <Tag tone="info">{r.roleName || r.roleId}</Tag> },
                { key: "scope", title: "作用域", render: (r) => r.appScope || r.resourceScope || "整个环境" },
                {
                  key: "actions",
                  title: "操作",
                  render: (r) => (
                    <Button variant="link" className="danger-text" onClick={async () => {
                      try {
                        await api.del(envPath(envId, `/bindings/${encodeURIComponent(r.id)}`));
                        membersQ.refetch();
                        toast.success("已移除绑定");
                      } catch (err) { toast.error(err.message); }
                    }}>移除</Button>
                  ),
                },
              ]}
            />
          ) : null}

          {section === "policies" ? (
            <div className="col" style={{ gap: 12 }}>
              <Alert tone="info">收窄策略只做拒绝收窄、不放宽授权；环境管理员不受收窄规则约束。</Alert>
              <DataTable
                loading={policiesQ.loading}
                rows={normalizeList(policiesQ.data)}
                emptyTitle="暂无收窄拒绝策略"
                columns={[
                  { key: "name", title: "策略名称", render: (r) => <span className="name">{r.name || r.id}</span> },
                  { key: "permission", title: "拒绝权限项", mono: true },
                  { key: "scope", title: "作用域", mono: true },
                ]}
              />
            </div>
          ) : null}

          {section === "risk" ? (
            <div className="col" style={{ gap: 12 }}>
              <Alert tone="info">开启高危操作审批后，操作员执行前须提交申请，由另一位具有审批权限的成员批准（24 小时内一次性核销）。</Alert>
              <DataTable
                loading={riskQ.loading}
                rows={normalizeList(riskQ.data?.policies || riskQ.data)}
                emptyTitle="暂无高危操作策略"
                columns={[
                  { key: "operation", title: "受控动作", mono: true },
                  { key: "description", title: "说明" },
                  {
                    key: "enabled",
                    title: "需双人审批",
                    render: (r) => (
                      <Switch
                        checked={Boolean(r.enabled || r.requireApproval)}
                        onChange={async (v) => {
                          try {
                            await api.put(envPath(envId, `/approval-policies/${encodeURIComponent(r.operation)}`), { enabled: v, requireApproval: v });
                            toast.success("策略已更新");
                            riskQ.refetch();
                          } catch (err) { toast.error(err.message); }
                        }}
                      />
                    ),
                  },
                ]}
              />
            </div>
          ) : null}

          {section === "targets" ? (
            <div className="col" style={{ gap: 16 }}>
              <Alert tone="info">受保护目标（protected=true）上的发布、部署与交付工程均须通过已批准的变更单放行。</Alert>
              <DataTable
                compact
                inset
                loading={settingsQ.loading}
                rows={normalizeList(settingsQ.data?.environments || settingsQ.data?.targets)}
                emptyTitle="暂无部署目标"
                columns={[
                  { key: "name", title: "目标名称", mono: true },
                  { key: "protected", title: "受保护", render: (r) => <Tag tone={r.protected ? "error" : "neutral"}>{r.protected ? "受保护（需变更）" : "普通目标"}</Tag> },
                ]}
              />
            </div>
          ) : null}

          {section === "integrations" ? (
            <div className="col" style={{ gap: 16 }}>
              <DataTable
                compact
                inset
                loading={integrationsQ.loading}
                rows={normalizeList(integrationsQ.data)}
                emptyTitle="未配置环境覆盖连接（沿用平台默认）"
                columns={[
                  { key: "kind", title: "集成类型", mono: true },
                  { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} label={r.statusLabel || r.status} /> },
                  { key: "hasCredentials", title: "凭据", render: (r) => <Tag tone={r.hasCredentials ? "success" : "neutral"}>{r.hasCredentials ? "已设置" : "未设置"}</Tag> },
                  {
                    key: "actions",
                    title: "操作",
                    render: (r) => (
                      <Button variant="link" onClick={async () => {
                        try {
                          await api.post(envPath(envId, `/integrations/${encodeURIComponent(r.kind)}/test`), {});
                          toast.success(`${r.kind} 连接测试通过`);
                          integrationsQ.refetch();
                        } catch (err) { toast.error(err.message); }
                      }}>测试连接</Button>
                    ),
                  },
                ]}
              />
              <div className="card card-pad">
                <h3 className="card-title" style={{ marginBottom: 12 }}>配置环境覆盖（含平台直控 Kubernetes 集群）</h3>
                <div className="form">
                  <FormField label="集成类型">
                    <Select
                      value={intKind}
                      onChange={(e) => setIntKind(e.target.value)}
                      options={[
                        { value: "k8s_cluster", label: "Kubernetes 集群（k8s_cluster）" },
                        { value: "object_store", label: "对象存储（object_store）" },
                        { value: "oci_registry", label: "镜像仓库（oci_registry）" },
                        { value: "delivery_storage", label: "交付存储（delivery_storage）" },
                      ]}
                    />
                  </FormField>
                  <FormField label="非密配置 JSON"><Input value={intConfigJson} onChange={(e) => setIntConfigJson(e.target.value)} /></FormField>
                  <FormField label="凭据 / kubeconfig（加密只写不读）" optional><Input type="password" value={intSecret} placeholder="留空表示不修改已有凭据" onChange={(e) => setIntSecret(e.target.value)} /></FormField>
                  <Button
                    variant="primary"
                    onClick={async () => {
                      try {
                        const credentials = intSecret ? (intKind === "k8s_cluster" ? { kubeconfig: intSecret } : { secretKey: intSecret }) : undefined;
                        await api.put(envPath(envId, `/integrations/${encodeURIComponent(intKind)}`), {
                          enabled: true,
                          config: JSON.parse(intConfigJson || "{}"),
                          credentials,
                        });
                        toast.success("环境集成配置已加密保存");
                        setIntSecret("");
                        integrationsQ.refetch();
                      } catch (err) { toast.error(err.message); }
                    }}
                  >
                    保存环境覆盖
                  </Button>
                </div>
              </div>
            </div>
          ) : null}

          {section === "api-rules" ? (
            <DataTable
              loading={apiRulesQ.loading}
              rows={normalizeList(apiRulesQ.data)}
              emptyTitle="暂无平台侧 API 调用白名单规则"
              columns={[
                { key: "appId", title: "应用" },
                { key: "urlPrefix", title: "允许 HTTPS 地址前缀", mono: true },
                { key: "authType", title: "认证方式", render: (r) => <Tag>{r.authType || "none"}</Tag> },
              ]}
            />
          ) : null}

          {section === "files" ? (
            <DataTable
              loading={filesQ.loading}
              rows={normalizeList(filesQ.data)}
              emptyTitle="暂无交付文件"
              columns={[
                { key: "path", title: "文件路径", mono: true, render: (r) => r.path || r.pathname || r.name },
                { key: "size", title: "大小", num: true },
              ]}
            />
          ) : null}
        </div>
      </div>

      <Modal open={addMemberOpen} size="sm" title="添加环境成员绑定" onClose={() => setAddMemberOpen(false)} footer={<><Button onClick={() => setAddMemberOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(envId, "/bindings"), { subjectType: "user", subjectId: memberForm.subjectId.trim(), roleId: memberForm.roleId });
          toast.success("成员绑定已添加");
          setAddMemberOpen(false);
          membersQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>添加</Button></>}>
        <FormField label="用户 ID" required><Input value={memberForm.subjectId} onChange={(e) => setMemberForm({ ...memberForm, subjectId: e.target.value })} /></FormField>
        <FormField label="环境角色">
          <Select value={memberForm.roleId} onChange={(e) => setMemberForm({ ...memberForm, roleId: e.target.value })} options={[{ value: "env_admin", label: "环境管理员" }, { value: "env_operator", label: "环境操作员" }, { value: "env_viewer", label: "环境只读成员" }]} />
        </FormField>
      </Modal>

      <Modal open={ruleOpen} title="新建平台侧接口调用规则" onClose={() => setRuleOpen(false)} footer={<><Button onClick={() => setRuleOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(envId, "/api-call-rules"), ruleForm);
          toast.success("接口调用规则已保存");
          setRuleOpen(false);
          apiRulesQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="所属应用"><Input value={ruleForm.appId} onChange={(e) => setRuleForm({ ...ruleForm, appId: e.target.value })} /></FormField>
        <FormField label="HTTPS 地址前缀" required><Input value={ruleForm.urlPrefix} onChange={(e) => setRuleForm({ ...ruleForm, urlPrefix: e.target.value })} /></FormField>
        <FormField label="认证方式">
          <Select value={ruleForm.authType} onChange={(e) => setRuleForm({ ...ruleForm, authType: e.target.value })} options={[{ value: "none", label: "无认证" }, { value: "bearer", label: "Bearer 令牌" }, { value: "basic", label: "基本认证" }, { value: "hmac_sha256", label: "HMAC-SHA256" }]} />
        </FormField>
      </Modal>
    </SplitCard>
  );
}
