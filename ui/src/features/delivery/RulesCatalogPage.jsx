// 制品规则与服务目录（P6-04，DESIGN.md 7.10，统一走 /artifact-rulesets、/artifact-rules、/checks）。
import React, { useState } from "react";
import {
  Button,
  ConfirmDanger,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  StatusDot,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export function ArtifactRulesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [createOpen, setCreateOpen] = useState(false);
  const [name, setName] = useState("");
  const [sourcePattern, setSourcePattern] = useState("");
  const [targetPattern, setTargetPattern] = useState("");
  const [delTarget, setDelTarget] = useState(null);

  const rulesQ = useQuery(
    ["artifact-rules", activeEnvId],
    () => api.get(envPath(activeEnvId, "/artifact-rules")),
    { enabled: Boolean(activeEnvId) },
  );

  async function createRule() {
    if (!name.trim()) {
      toast.warning("请填写规则名称");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/artifact-rules"), {
        name: name.trim(),
        sourcePathRule: sourcePattern.trim(),
        targetPathRule: targetPattern.trim(),
      });
      toast.success("制品规则已创建");
      setCreateOpen(false);
      setName("");
      setSourcePattern("");
      setTargetPattern("");
      rulesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={rulesQ.updatedAt}
        onRefresh={rulesQ.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setCreateOpen(true)}>新建制品规则</Button>}
      />
      <DataTable
        loading={rulesQ.loading}
        error={rulesQ.error}
        onRetry={rulesQ.refetch}
        rows={normalizeList(rulesQ.data)}
        emptyTitle="暂无制品规则"
        emptyDesc="交付与运维作业共享同一份制品路径规则。"
        columns={[
          { key: "name", title: "规则名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "sourcePathRule", title: "对象存储路径规则", mono: true, render: (r) => r.sourcePathRule || r.objectPathRule || "—" },
          { key: "targetPathRule", title: "目标 / 镜像路径规则", mono: true, render: (r) => r.targetPathRule || r.registryPathRule || "—" },
          { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={() => setDelTarget(r)}>删除</Button>
            ),
          },
        ]}
      />
      <Modal
        open={createOpen}
        title="新建制品规则"
        onClose={() => setCreateOpen(false)}
        footer={(
          <>
            <Button onClick={() => setCreateOpen(false)}>取消</Button>
            <Button variant="primary" onClick={createRule}>保存</Button>
          </>
        )}
      >
        <FormField label="规则名称" required><Input value={name} onChange={(e) => setName(e.target.value)} /></FormField>
        <FormField label="对象存储路径规则"><Input value={sourcePattern} placeholder="{version}/packages/*" onChange={(e) => setSourcePattern(e.target.value)} /></FormField>
        <FormField label="镜像 / 目标路径规则"><Input value={targetPattern} placeholder="{registry}/{namespace}/{service}:{version}" onChange={(e) => setTargetPattern(e.target.value)} /></FormField>
      </Modal>
      <ConfirmDanger
        open={Boolean(delTarget)}
        title={`删除制品规则“${delTarget?.name || ""}”`}
        description="删除后不可恢复。"
        onClose={() => setDelTarget(null)}
        onConfirm={async () => {
          try {
            await api.del(envPath(activeEnvId, `/artifact-rules/${encodeURIComponent(delTarget.id)}`));
            setDelTarget(null);
            rulesQ.refetch();
            toast.success("已删除制品规则");
          } catch (err) { toast.error(err.message); }
        }}
      />
    </PageCard>
  );
}

export function ServiceCatalogPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();

  const inventoryQ = useQuery(
    ["catalog-inventory", activeEnvId],
    () => api.get(envPath(activeEnvId, "/site/inventory")).catch(() => []),
    { enabled: Boolean(activeEnvId) },
  );
  const checksQ = useQuery(
    ["catalog-checks", activeEnvId],
    () => api.get(envPath(activeEnvId, "/checks")).catch(() => []),
    { enabled: Boolean(activeEnvId) },
  );

  const checks = normalizeList(checksQ.data);
  const inv = normalizeList(inventoryQ.data);

  return (
    <PageCard>
      <Toolbar
        updatedAt={checksQ.updatedAt}
        onRefresh={() => { inventoryQ.refetch(); checksQ.refetch(); }}
      />
      <DataTable
        loading={checksQ.loading}
        error={checksQ.error}
        onRetry={checksQ.refetch}
        rows={checks.length > 0 ? checks : inv}
        emptyTitle="暂无服务目录与检查项"
        emptyDesc="引入产品版本或创建服务检查项后，此处集中展示服务层级与检查探针。"
        columns={[
          { key: "name", title: "服务 / 检查项", render: (r) => <span className="name">{r.name || r.serviceName}</span> },
          { key: "kind", title: "类型", render: (r) => <Tag>{r.kind || r.checkType || r.targetKind || "service"}</Tag> },
          { key: "target", title: "检查目标 / 地址", mono: true, render: (r) => r.target || r.targetKey || "—" },
          { key: "status", title: "状态", render: (r) => <StatusDot status={r.lastStatus || r.sourceStatus || (r.enabled ? "enabled" : "disabled")} /> },
          {
            key: "actions",
            title: "操作",
            render: (r) => r.id && r.kind ? (
              <Button
                variant="link"
                onClick={async () => {
                  try {
                    await api.post(envPath(activeEnvId, `/checks/${encodeURIComponent(r.id)}/run`), {});
                    toast.success("已触发一次试运行检查");
                    checksQ.refetch();
                  } catch (err) { toast.error(err.message); }
                }}
              >
                试运行
              </Button>
            ) : "—",
          },
        ]}
      />
    </PageCard>
  );
}
