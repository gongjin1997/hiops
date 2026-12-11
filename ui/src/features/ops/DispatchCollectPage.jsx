// 文件分发与文件收集（P6-11，DESIGN.md 7.10，经执行内核调度并接入高危审批单选择）。
import React, { useState } from "react";
import {
  Alert,
  ApprovalField,
  Button,
  FormField,
  Input,
  PageCard,
  Select,
  Switch,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { useRouter } from "../../lib/router";
import { normalizeList } from "../../lib/format";

export default function DispatchCollectPage({ mode = "dispatch" }) {
  const { activeEnvId } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();
  const isDispatch = mode === "dispatch";

  const [artifactId, setArtifactId] = useState("");
  const [sourcePath, setSourcePath] = useState("");
  const [targetPath, setTargetPath] = useState("/opt/hiops/files/");
  const [hosts, setHosts] = useState("");
  const [account, setAccount] = useState("root");
  const [overwrite, setOverwrite] = useState(true);
  const [approvalOrderId, setApprovalOrderId] = useState("");
  const [busy, setBusy] = useState(false);

  const artifactsQ = useQuery(["ops-artifacts", activeEnvId], () => api.get(envPath(activeEnvId, "/software-artifacts")).catch(() => []), { enabled: Boolean(activeEnvId) && isDispatch });
  const nodesQ = useQuery(["ops-nodes", activeEnvId], () => api.get(envPath(activeEnvId, "/nodes")).catch(() => []), { enabled: Boolean(activeEnvId) });

  async function submit(e) {
    e.preventDefault();
    const targets = hosts.split(/[,\s]+/).map((s) => s.trim()).filter(Boolean);
    if (targets.length === 0 || !targetPath.trim()) {
      toast.warning("请填写目标主机与路径");
      return;
    }
    setBusy(true);
    try {
      const headers = approvalOrderId ? { "X-Approval-Order-Id": approvalOrderId } : {};
      if (isDispatch) {
        await api.post(envPath(activeEnvId, "/ops/file-dispatch"), {
          name: `文件分发:${targetPath.trim()}`,
          path: targetPath.trim(),
          content: sourcePath.trim() || artifactId || "",
          hosts: targets,
          executeUser: account.trim() || undefined,
        }, { headers, idempotent: true });
        toast.success("文件分发作业已提交至执行内核");
      } else {
        await api.post(envPath(activeEnvId, "/ops/file-collect"), {
          name: `文件收集:${targetPath.trim()}`,
          path: targetPath.trim(),
          hosts: targets,
        }, { headers, idempotent: true });
        toast.success("文件收集作业已提交");
      }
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
            {isDispatch
              ? "文件分发统一经执行内核调度，按每台主机在线通道自动分发并校验摘要。"
              : "文件收集将从目标主机安全拉取指定路径文件，全部记录写入环境审计。"}
          </Alert>
          <ApprovalField
            envId={activeEnvId}
            operation={isDispatch ? "file.dispatch" : "file.collect"}
            value={approvalOrderId}
            onChange={setApprovalOrderId}
          />
          {isDispatch ? (
            <>
              <FormField label="软件仓库制品" optional>
                <Select
                  value={artifactId}
                  placeholder="从软件仓库选择制品"
                  onChange={(e) => setArtifactId(e.target.value)}
                  options={normalizeList(artifactsQ.data).map((a) => ({ value: a.id, label: `${a.name} ${a.version || ""}` }))}
                />
              </FormField>
              <FormField label="或源文件路径" optional><Input value={sourcePath} placeholder="/opt/hiops/packages/app.tar.gz" onChange={(e) => setSourcePath(e.target.value)} /></FormField>
            </>
          ) : null}
          <FormField label={isDispatch ? "目标路径" : "待收集文件路径"} required>
            <Input value={targetPath} onChange={(e) => setTargetPath(e.target.value)} />
          </FormField>
          <FormField
            label="目标主机 / 节点（逗号分隔）"
            required
            help={`当前环境节点：${normalizeList(nodesQ.data).map((n) => n.name || n.address).slice(0, 6).join(", ") || "暂无"}`}
          >
            <Input value={hosts} placeholder="node-1, node-2" onChange={(e) => setHosts(e.target.value)} />
          </FormField>
          <FormField label="执行账号" optional><Input value={account} onChange={(e) => setAccount(e.target.value)} /></FormField>
          {isDispatch ? (
            <FormField label="覆盖策略"><Switch checked={overwrite} onChange={setOverwrite} label="替换已存在的文件" /></FormField>
          ) : null}
          <div className="form-actions">
            <Button type="submit" variant="primary" loading={busy}>{isDispatch ? "开始分发" : "开始收集"}</Button>
          </div>
        </form>
      </div>
    </PageCard>
  );
}
