// 第 2 轨交付工程详情（P6-04，DESIGN.md 7.3.2 / 03-project-scene.png & 04-project-deploy.png + 2026-12-11 业务评审）。
// 步骤树、状态与门控完全由后端 /delivery/projects/{id} 返回 JSON 驱动，推进全走命令式动作与 SSE。
import React, { useEffect, useMemo, useState } from "react";
import {
  Alert,
  Button,
  CardFoot,
  CodeViewer,
  CopyText,
  DataTable,
  Descriptions,
  ErrorState,
  FormField,
  Input,
  KeyValueStrip,
  LoadingSkeleton,
  LogViewer,
  Modal,
  ObjectPanel,
  SegmentBar,
  SplitCard,
  StatusDot,
  StatusTag,
  StepTree,
  Tag,
  TextArea,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { subscribeEventStream } from "../../lib/request/stream";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";
import { isTerminalStatus, SCENARIO_META } from "../../lib/status";

export default function ProjectDetailPage({ projectId }) {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [selectedStep, setSelectedStep] = useState("");
  const [actionBusy, setActionBusy] = useState("");
  const [reasonModal, setReasonModal] = useState(null); // { action: "skip"|"waive"|"cancel"|"signoff", title }
  const [reasonText, setReasonText] = useState("");
  const [signerName, setSignerName] = useState("");
  const [changeOrderId, setChangeOrderId] = useState("");
  const [liveEvents, setLiveEvents] = useState([]);
  const [reportModal, setReportModal] = useState(false);
  const [returnPkg, setReturnPkg] = useState(null);

  const detailQ = useQuery(
    ["delivery-v2-detail", activeEnvId, projectId],
    () => api.get(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}`)),
    {
      enabled: Boolean(activeEnvId && projectId),
      pollMs: 5000,
      isTerminal: (d) => isTerminalStatus(d?.project?.status || d?.status),
    },
  );

  const planQ = useQuery(
    ["delivery-v2-plan", activeEnvId, projectId],
    () => api.get(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/plan`)),
    { enabled: Boolean(activeEnvId && projectId) },
  );

  const reportQ = useQuery(
    ["delivery-v2-report", activeEnvId, projectId],
    () => api.get(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/acceptance-report`), { query: { format: "json" } }),
    { enabled: Boolean(activeEnvId && projectId && reportModal) },
  );

  // 订阅后端 SSE 事件流
  useEffect(() => {
    if (!activeEnvId || !projectId) return undefined;
    return subscribeEventStream(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/events`), {
      onEvent: (ev) => {
        setLiveEvents((prev) => [...prev.slice(-199), `[${new Date().toLocaleTimeString()}] ${typeof ev.data === "string" ? ev.data : JSON.stringify(ev.data)}`]);
        detailQ.refetch();
        planQ.refetch();
      },
    });
  }, [activeEnvId, projectId]);

  const data = detailQ.data || {};
  const project = data.project || data;
  const stepTree = useMemo(() => (Array.isArray(data.stepTree) ? data.stepTree : Array.isArray(data.steps) ? data.steps : []), [data]);
  const flatSteps = useMemo(() => {
    const out = [];
    const walk = (arr) => {
      for (const n of arr || []) {
        out.push(n);
        if (Array.isArray(n.children)) walk(n.children);
      }
    };
    walk(stepTree);
    return out;
  }, [stepTree]);
  const activeStepObj = flatSteps.find((s) => (s.key || s.id) === selectedStep) || null;
  const gates = Array.isArray(data.gates) ? data.gates : [];
  const planItems = normalizeList(planQ.data?.items || data.planItems || planQ.data);

  useEffect(() => {
    if (!selectedStep && stepTree.length > 0) {
      setSelectedStep(project.currentStep || stepTree[0].key || stepTree[0].id);
    }
  }, [selectedStep, stepTree, project.currentStep]);

  async function runAction(action, body = {}) {
    setActionBusy(action);
    try {
      await api.post(
        envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/actions/${encodeURIComponent(action)}`),
        body,
        { idempotent: true },
      );
      toast.success(`已执行动作：${action}`);
      detailQ.refetch();
      planQ.refetch();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setActionBusy("");
    }
  }

  async function generatePlan() {
    setActionBusy("plan");
    try {
      await api.post(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/plan`), {}, { idempotent: true });
      toast.success("已按目标版本 × 现网台账 × 部署规划生成确定性计划");
      detailQ.refetch();
      planQ.refetch();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setActionBusy("");
    }
  }

  async function submitReasonModal() {
    if (!reasonModal) return;
    if (!reasonText.trim()) {
      toast.warning("请填写原因说明");
      return;
    }
    if (reasonModal.action === "signoff") {
      setActionBusy("signoff");
      try {
        await api.post(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/acceptance-report/signoff`), {
          signedBy: signerName.trim() || "客户代表",
          note: reasonText.trim(),
        });
        toast.success("客户签收已记录");
        setReasonModal(null);
        setReasonText("");
        reportQ.refetch();
      } catch (err) {
        toast.error(err.message);
      } finally {
        setActionBusy("");
      }
      return;
    }
    await runAction(reasonModal.action, {
      stepKey: selectedStep,
      reason: reasonText.trim(),
    });
    setReasonModal(null);
    setReasonText("");
  }

  async function exportReturnPackage() {
    setActionBusy("return-package");
    try {
      const pkg = await api.post(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/return-package`), {});
      setReturnPkg(pkg);
      toast.success("已生成带完整性摘要的交付回传包");
    } catch (err) {
      toast.error(err.message);
    } finally {
      setActionBusy("");
    }
  }

  if (detailQ.loading && !detailQ.data) {
    return <section className="card fill"><LoadingSkeleton rows={8} /></section>;
  }
  if (detailQ.error && !detailQ.data) {
    return <section className="card fill"><ErrorState error={detailQ.error} onRetry={detailQ.refetch} /></section>;
  }

  const readOnly = Boolean(project.readOnly || project.status === "accepted" || project.status === "abandoned");
  const okCount = planItems.filter((i) => i.status === "succeeded").length;
  const runCount = planItems.filter((i) => i.status === "running").length;
  const errCount = planItems.filter((i) => i.status === "failed").length;
  const warnCount = planItems.filter((i) => i.status === "unconfirmed" || i.status === "manual_intervention").length;

  return (
    <SplitCard>
      <div className="pane pane-left">
        <ObjectPanel
          title={project.name || projectId}
          badges={(
            <>
              <StatusTag status={project.status} />
              <Tag>{SCENARIO_META[project.scenario]?.label || project.scenario}</Tag>
            </>
          )}
          facts={[
            { label: "产品", value: project.product },
            { label: "目标版本", value: project.targetVersion, mono: true },
            { label: "计划冻结", value: project.planFrozen ? "已冻结不可改" : "未冻结" },
            { label: "更新时间", value: formatTime(project.updatedAt) },
          ]}
        />
        <StepTree
          nodes={stepTree}
          activeKey={selectedStep}
          onSelect={(n) => setSelectedStep(n.key || n.id)}
        />
      </div>

      <div className="pane fill">
        <div className="step-head line">
          <h2 className="title">{activeStepObj?.label || selectedStep || project.currentStep || "规划与执行"}</h2>
          <div className="extra">
            {project.acceptanceReportId ? (
              <>
                <Button icon="file" onClick={() => setReportModal(true)}>验收报告</Button>
                <Button icon="download" loading={actionBusy === "return-package"} onClick={exportReturnPackage}>导出回传包</Button>
              </>
            ) : null}
            {!readOnly ? (
              <>
                <Button onClick={generatePlan} loading={actionBusy === "plan"} disabled={project.planFrozen}>生成计划</Button>
                <Button onClick={() => runAction("approve")} loading={actionBusy === "approve"} disabled={project.planFrozen}>批准并冻结计划</Button>
                <Button variant="primary" icon="play" loading={actionBusy === "start"} onClick={() => runAction("start", changeOrderId ? { changePlanId: changeOrderId } : {})}>开始执行</Button>
                <Button onClick={() => runAction("verify")} loading={actionBusy === "verify"}>执行调测</Button>
                <Button onClick={() => runAction("retry")} loading={actionBusy === "retry"}>重试失败项</Button>
              </>
            ) : null}
          </div>
        </div>

        <div className="scroll fill card-pad">
          <div className="col" style={{ gap: 16 }}>
            {activeStepObj?.description ? (
              <Alert tone="info" title={activeStepObj.dataSource ? `数据来源：${activeStepObj.dataSource}` : "步骤说明"}>
                <div>{activeStepObj.description}</div>
                {activeStepObj.actionHint ? <div className="hint" style={{ marginTop: 4 }}>操作指引：{activeStepObj.actionHint}</div> : null}
              </Alert>
            ) : null}

            {readOnly ? (
              <Alert tone="success" title="该交付工程已归档只读">
                全部计划与验收快照已固化，可随时导出 JSON/Excel/PDF 验收报告或跨现场交付回传包。
              </Alert>
            ) : null}

            {gates.length > 0 ? (
              <Alert tone="warning" title="当前门控条件未全部满足">
                <ul style={{ marginTop: 4 }}>
                  {gates.map((g, i) => (
                    <li key={i}>• [{g.gate || g.code}] {g.message}</li>
                  ))}
                </ul>
              </Alert>
            ) : null}

            <KeyValueStrip
              items={[
                { label: "执行方式", value: "显式 DAG / M1→M2 串行、M3 并行" },
                { label: "计划 SHA-256", value: project.planDigest ? <CopyText text={project.planDigest} truncate /> : "未生成" },
                { label: "执行内核运行", value: project.executionRunId ? <CopyText text={project.executionRunId} truncate /> : "—" },
                { label: "受保护目标变更单", value: changeOrderId || "（按需填写）" },
              ]}
            />

            {!readOnly ? (
              <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                <div style={{ width: 260 }}>
                  <Input
                    size="sm"
                    placeholder="受保护目标已批准变更单 ID（选填）"
                    value={changeOrderId}
                    onChange={(e) => setChangeOrderId(e.target.value)}
                  />
                </div>
                <Button size="sm" onClick={() => runAction("pause")} loading={actionBusy === "pause"}>暂停</Button>
                <Button size="sm" onClick={() => runAction("resume")} loading={actionBusy === "resume"}>继续</Button>
                <Button size="sm" onClick={() => setReasonModal({ action: "skip", title: "跳过当前步骤（需写理由）" })}>跳过</Button>
                <Button size="sm" onClick={() => setReasonModal({ action: "waive", title: "豁免门控项（需写理由）" })}>豁免</Button>
                <Button size="sm" variant="danger-outline" onClick={() => setReasonModal({ action: "cancel", title: "取消交付工程" })}>取消工程</Button>
              </div>
            ) : null}

            {planItems.length > 0 ? (
              <SegmentBar ok={okCount} run={runCount} warn={warnCount} err={errCount} total={planItems.length} />
            ) : null}

            <div className="card stack">
              <DataTable
                compact
                inset
                rows={planItems}
                emptyTitle="尚未生成交付计划"
                emptyDesc="点击右上角“生成计划”，由后端按目标版本 × 现网台账 × 部署规划自动推导。"
                columns={[
                  { key: "serviceName", title: "服务", render: (r) => <span className="name">{r.serviceName}</span> },
                  { key: "tier", title: "层级", render: (r) => <Tag>{r.tier || "M3"}</Tag> },
                  { key: "targetKey", title: "目标主机 / 工作负载", mono: true },
                  { key: "action", title: "规划动作", render: (r) => <Tag tone={r.action === "skip" ? "neutral" : "info"}>{r.action}</Tag> },
                  { key: "versionDiff", title: "版本变更", mono: true, render: (r) => `${r.fromVersion || "无"} → ${r.toVersion || project.targetVersion || "—"}` },
                  { key: "status", title: "执行状态", render: (r) => <StatusDot status={r.status} /> },
                ]}
              />
            </div>

            {liveEvents.length > 0 ? (
              <div className="card stack" style={{ height: 200 }}>
                <LogViewer lines={liveEvents} emptyText="等待 SSE 事件流…" />
              </div>
            ) : null}
          </div>
        </div>

        {!readOnly ? (
          <CardFoot>
            <Button onClick={() => runAction("next")} loading={actionBusy === "next"}>下一步</Button>
            <Button
              variant="primary"
              style={{ marginLeft: "auto" }}
              loading={actionBusy === "accept"}
              onClick={() => runAction("accept")}
            >
              验收并生成不可变报告
            </Button>
          </CardFoot>
        ) : null}
      </div>

      <Modal
        open={Boolean(reasonModal)}
        title={reasonModal?.title || "填写说明"}
        busy={Boolean(actionBusy)}
        onClose={() => setReasonModal(null)}
        footer={(
          <>
            <Button onClick={() => setReasonModal(null)}>取消</Button>
            <Button variant="primary" loading={Boolean(actionBusy)} onClick={submitReasonModal}>确认</Button>
          </>
        )}
      >
        {reasonModal?.action === "signoff" ? (
          <FormField label="签收人" required>
            <Input value={signerName} placeholder="客户或验收方姓名" onChange={(e) => setSignerName(e.target.value)} />
          </FormField>
        ) : null}
        <FormField label="理由 / 备注" required help="将写入不可变审计日志与验收报告。">
          <TextArea value={reasonText} placeholder="请输入详细依据" onChange={(e) => setReasonText(e.target.value)} />
        </FormField>
      </Modal>

      <Modal
        open={reportModal}
        size="lg"
        title="不可变交付验收报告"
        onClose={() => setReportModal(false)}
        footer={(
          <>
            <a className="btn" href={api.downloadUrl(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/acceptance-report`), { format: "xlsx" })} target="_blank" rel="noreferrer">导出 Excel</a>
            <a className="btn" href={api.downloadUrl(envPath(activeEnvId, `/delivery/projects/${encodeURIComponent(projectId)}/acceptance-report`), { format: "pdf" })} target="_blank" rel="noreferrer">导出 PDF</a>
            <Button onClick={() => setReasonModal({ action: "signoff", title: "记录客户签收" })}>记录客户签收</Button>
            <Button variant="primary" onClick={() => setReportModal(false)}>关闭</Button>
          </>
        )}
      >
        {reportQ.loading ? <LoadingSkeleton rows={4} /> : reportQ.error ? <ErrorState error={reportQ.error} onRetry={reportQ.refetch} /> : (
          <div className="col" style={{ gap: 16 }}>
            <Descriptions
              cols={2}
              items={[
                { label: "报告编号", value: reportQ.data?.id, mono: true },
                { label: "完整性 SHA-256", value: <CopyText text={reportQ.data?.reportDigest} truncate /> },
                { label: "验收人", value: reportQ.data?.acceptedBy },
                { label: "客户签收", value: reportQ.data?.signedBy || "尚未签收" },
              ]}
            />
            <CodeViewer language="json" code={JSON.stringify(reportQ.data || {}, null, 2)} />
          </div>
        )}
      </Modal>

      <Modal open={Boolean(returnPkg)} size="lg" title="跨现场交付回传包（带 SHA-256 摘要）" onClose={() => setReturnPkg(null)}>
        <CodeViewer language="json" code={JSON.stringify(returnPkg || {}, null, 2)} />
      </Modal>
    </SplitCard>
  );
}
