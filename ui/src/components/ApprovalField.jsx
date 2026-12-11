// 高危操作审批单选择与快捷申请组件（DESIGN.md 8.3 & 7.11）。
import React, { useState } from "react";
import { api, envPath } from "../lib/request/client";
import { useQuery } from "../lib/query";
import { Button } from "./Button";
import { FormField, Select, TextArea } from "./Form";
import { Modal, useToast } from "./Overlay";
import { Alert } from "./PageState";

export function ApprovalField({ envId, operation, value, onChange }) {
  const toast = useToast();
  const [applyOpen, setApplyOpen] = useState(false);
  const [reason, setReason] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const policiesQ = useQuery(
    ["approval-policies", envId],
    () => api.get(envPath(envId, "/approval-policies")),
    { enabled: Boolean(envId) },
  );

  const approvalsQ = useQuery(
    ["approvals-orders", envId, operation],
    () => api.get(envPath(envId, "/approvals"), { query: { scope: "submitted" } }),
    { enabled: Boolean(envId) },
  );

  const policyList = Array.isArray(policiesQ.data) ? policiesQ.data : policiesQ.data?.items || policiesQ.data?.policies || [];
  const activePolicy = policyList.find((p) => (p.operation || p.code) === operation && (p.enabled || p.requireApproval));

  const items = Array.isArray(approvalsQ.data) ? approvalsQ.data : approvalsQ.data?.items || [];
  const approvedOrders = items.filter((a) => (a.type === "operation_risk" || a.kind === "operation_risk") && a.status === "approved");

  async function submitRequest() {
    if (!reason.trim()) {
      toast.warning("请填写申请理由");
      return;
    }
    setSubmitting(true);
    try {
      const created = await api.post(envPath(envId, "/approvals/operation-risk"), {
        operation,
        reason: reason.trim(),
        summary: `申请执行高危操作 ${operation}`,
      }, { idempotent: true });
      toast.success("已提交高危操作审批申请，请等待另一位审批人批准");
      setApplyOpen(false);
      setReason("");
      approvalsQ.refetch();
      if (created?.id && onChange) onChange(created.id);
    } catch (err) {
      toast.error(err.message);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div className="field">
      {activePolicy ? (
        <Alert tone="warning" title="当前环境已对该操作开启高危审批">
          执行前须提供由另一位审批人批准的有效审批单（24 小时内一次性核销）。
        </Alert>
      ) : null}
      <div style={{ marginTop: activePolicy ? 12 : 0 }}>
        <FormField
          label="高危操作审批单"
          optional={!activePolicy}
          required={Boolean(activePolicy)}
          help="若已开启高危审批策略，请选择已批准的审批单或直接发起申请。"
        >
          <div style={{ display: "flex", gap: 8 }}>
            <div style={{ flex: 1 }}>
              <Select
                value={value || ""}
                onChange={(e) => onChange && onChange(e.target.value)}
                placeholder="不关联审批单（或选择已批准单号）"
                options={approvedOrders.map((o) => ({
                  value: o.id,
                  label: `${o.id} · ${o.title || o.summary || operation}`,
                }))}
              />
            </div>
            <Button onClick={() => setApplyOpen(true)}>发起审批申请</Button>
          </div>
        </FormField>
      </div>
      <Modal
        open={applyOpen}
        title="发起高危操作审批申请"
        busy={submitting}
        onClose={() => setApplyOpen(false)}
        footer={(
          <>
            <Button onClick={() => setApplyOpen(false)} disabled={submitting}>取消</Button>
            <Button variant="primary" loading={submitting} onClick={submitRequest}>提交申请</Button>
          </>
        )}
      >
        <FormField label="申请理由" required help="提交后需由另一位具有审批权限的成员在审批中心批准。">
          <TextArea
            value={reason}
            placeholder="请说明操作对象、变更背景与风险控制措施"
            onChange={(e) => setReason(e.target.value)}
          />
        </FormField>
      </Modal>
    </div>
  );
}
