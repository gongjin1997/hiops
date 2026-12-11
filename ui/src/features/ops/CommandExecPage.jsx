// 命令执行（P6-11，DESIGN.md 7.10：严禁临时任意命令，仅可选脚本仓库中已批准脚本 + 主机登记预检 + 高危审批）。
import React, { useState } from "react";
import {
  Alert,
  ApprovalField,
  Button,
  FormField,
  Input,
  PageCard,
  Select,
  TextArea,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { useRouter } from "../../lib/router";
import { normalizeList } from "../../lib/format";

export default function CommandExecPage() {
  const { activeEnvId } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();
  const [scriptId, setScriptId] = useState("");
  const [hosts, setHosts] = useState("");
  const [paramsJson, setParamsJson] = useState("{}");
  const [account, setAccount] = useState("root");
  const [approvalOrderId, setApprovalOrderId] = useState("");
  const [precheckRes, setPrecheckRes] = useState(null);
  const [busy, setBusy] = useState(false);

  const scriptsQ = useQuery(["ops-approved-scripts", activeEnvId], () => api.get(envPath(activeEnvId, "/ops/scripts")).catch(() => []), { enabled: Boolean(activeEnvId) });
  const nodesQ = useQuery(["ops-cmd-nodes", activeEnvId], () => api.get(envPath(activeEnvId, "/nodes")).catch(() => []), { enabled: Boolean(activeEnvId) });

  const approvedScripts = normalizeList(scriptsQ.data).filter((s) => s.status === "approved" || s.approvalStatus === "approved");

  async function runPrecheck() {
    if (!scriptId) {
      toast.warning("请先选择已批准脚本");
      return;
    }
    try {
      const targets = hosts.split(/[,\s]+/).map((s) => s.trim()).filter(Boolean);
      const res = await api.post(envPath(activeEnvId, "/ops/scripts/precheck"), { scriptId, hosts: targets });
      setPrecheckRes(res);
      toast.info("脚本主机登记预检完成");
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function submit(e) {
    e.preventDefault();
    const targets = hosts.split(/[,\s]+/).map((s) => s.trim()).filter(Boolean);
    if (!scriptId || targets.length === 0) {
      toast.warning("请选择已批准脚本并指定目标主机");
      return;
    }
    setBusy(true);
    try {
      const selectedScript = approvedScripts.find((s) => s.id === scriptId);
      const headers = approvalOrderId ? { "X-Approval-Order-Id": approvalOrderId } : {};
      await api.post(envPath(activeEnvId, "/ops/commands"), {
        name: selectedScript ? `命令执行:${selectedScript.name}` : undefined,
        scriptName: selectedScript?.name || scriptId,
        scriptDigest: selectedScript?.sha256 || selectedScript?.contentSha256 || "",
        scriptType: selectedScript?.language || "shell",
        hosts: targets,
        executeUser: account.trim() || undefined,
      }, { headers, idempotent: true });
      toast.success("命令执行作业已提交至执行内核");
      navigate(`/console/env/${encodeURIComponent(activeEnvId)}/ops/records`);
    } catch (err) {
      toast.error(err.message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <PageCard>
      <div className="scroll fill card-pad">
        <form onSubmit={submit} className="form">
          <Alert tone="info" className="field">
            安全基线：命令执行仅允许选择脚本仓库中经独立审批人批准并计算 SHA-256 摘要的脚本，不支持临时输入任意命令。
          </Alert>
          <ApprovalField envId={activeEnvId} operation="command.run" value={approvalOrderId} onChange={setApprovalOrderId} />
          <FormField label="已批准脚本" required>
            <Select
              value={scriptId}
              placeholder={approvedScripts.length ? "选择已批准脚本" : "暂无已批准脚本（请先前往脚本仓库批准）"}
              onChange={(e) => setScriptId(e.target.value)}
              options={approvedScripts.map((s) => ({ value: s.id, label: `${s.name} (${s.language || "shell"})` }))}
            />
          </FormField>
          <FormField
            label="目标主机（逗号分隔）"
            required
            help={`当前环境节点：${normalizeList(nodesQ.data).map((n) => n.name || n.address).slice(0, 6).join(", ") || "暂无"}`}
          >
            <Input value={hosts} placeholder="node-1, node-2" onChange={(e) => setHosts(e.target.value)} />
          </FormField>
          <FormField label="脚本参数（JSON）" optional><TextArea value={paramsJson} onChange={(e) => setParamsJson(e.target.value)} /></FormField>
          <FormField label="执行账号" optional><Input value={account} onChange={(e) => setAccount(e.target.value)} /></FormField>
          {precheckRes ? <Alert tone="info" className="field">预检结果：{JSON.stringify(precheckRes)}</Alert> : null}
          <div className="form-actions">
            <Button onClick={runPrecheck}>预检主机脚本登记</Button>
            <Button type="submit" variant="primary" loading={busy}>开始执行</Button>
          </div>
        </form>
      </div>
    </PageCard>
  );
}
