// 新建交付工程（P6-04，DESIGN.md 7.3.1 / 05-project-new.png，P5 表单页，场景来自 /delivery/scenarios）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  FormField,
  Input,
  OptionCards,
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
import { SCENARIO_META } from "../../lib/status";

export default function ProjectCreatePage() {
  const { activeEnvId } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();

  const [name, setName] = useState("");
  const [product, setProduct] = useState("");
  const [scenario, setScenario] = useState("deploy");
  const [targetVersionId, setTargetVersionId] = useState("");
  const [description, setDescription] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const scenariosQ = useQuery(
    ["delivery-scenarios", activeEnvId],
    () => api.get(envPath(activeEnvId, "/delivery/scenarios")),
    { enabled: Boolean(activeEnvId) },
  );
  const versionsQ = useQuery(
    ["product-versions-env", activeEnvId],
    () => api.get(envPath(activeEnvId, "/product-versions")),
    { enabled: Boolean(activeEnvId) },
  );

  const scenarios = normalizeList(scenariosQ.data);
  const scenarioOptions = (scenarios.length > 0 ? scenarios : Object.keys(SCENARIO_META).map((k) => ({ code: k }))).map((s) => {
    const key = s.code || s.key || s.id || s.scenario;
    return {
      value: key,
      label: s.label || s.name || s.title || SCENARIO_META[key]?.label || key,
      desc: s.description || SCENARIO_META[key]?.desc || "",
    };
  });

  const versions = normalizeList(versionsQ.data);

  async function submit(e) {
    e.preventDefault();
    if (!name.trim()) {
      setError("请填写工程名称");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const selectedVer = versions.find((v) => v.id === targetVersionId);
      const created = await api.post(envPath(activeEnvId, "/delivery/projects"), {
        name: name.trim(),
        scenario,
        targetVersionId: targetVersionId || undefined,
        product: selectedVer?.product || product.trim() || undefined,
        targetVersion: selectedVer?.version || undefined,
        description: description.trim() || undefined,
      }, { idempotent: true });
      toast.success("交付工程已创建");
      const id = created?.id || created?.project?.id;
      navigate(`/console/env/${encodeURIComponent(activeEnvId)}/delivery/projects/${encodeURIComponent(id)}`);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <PageCard>
      <div className="scroll fill card-pad">
        <form onSubmit={submit} className="form">
          <Alert tone="info" className="field">
            工程场景与步骤树由后端统一定义；产品版本来自平台级或环境本地产品版本库，创建后按“目标版本 × 现网台账 × 部署规划”生成确定性部署计划。
          </Alert>

          {error ? <Alert tone="error" className="field">{error}</Alert> : null}

          <FormField label="工程名称" required help="不超过 256 个字符，建议包含产品名、版本与目标站点。">
            <Input
              maxLength={256}
              placeholder="例如：sample-erp 1.0.0 华东生产首次部署"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </FormField>

          <FormField label="交付场景" required>
            <OptionCards value={scenario} onChange={setScenario} options={scenarioOptions} columns={2} />
          </FormField>

          <FormField
            label="目标产品版本"
            optional={scenario === "dialingTest" || scenario === "rollback"}
            required={scenario === "deploy" || scenario === "upgrade"}
            help="需先在“交付工程 › 产品版本库”引入清单第 2 版或导入环境本地第 1 版。"
          >
            <Select
              value={targetVersionId}
              placeholder="选择目标产品版本"
              onChange={(e) => {
                setTargetVersionId(e.target.value);
                const found = versions.find((v) => v.id === e.target.value);
                if (found?.product) setProduct(found.product);
              }}
              options={versions.map((v) => ({
                value: v.id,
                label: `${v.product} ${v.version}（${v.scope === "platform" ? "平台版" : "环境本地"} · v${v.formatVersion}）`,
              }))}
            />
          </FormField>

          <FormField
            label="产品标识"
            required={!targetVersionId}
            optional={Boolean(targetVersionId)}
            help="选择目标版本时自动带出；服务调测或回滚场景未选版本时必填。"
          >
            <Input
              placeholder="例如：sample-erp"
              value={product}
              onChange={(e) => setProduct(e.target.value)}
            />
          </FormField>

          <FormField label="描述" optional>
            <TextArea
              maxLength={512}
              placeholder="补充本次交付背景或窗口要求"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </FormField>

          <div className="form-actions">
            <Button type="submit" variant="primary" loading={busy}>创建并进入工程</Button>
            <Button onClick={() => navigate(`/console/env/${encodeURIComponent(activeEnvId)}/delivery/projects`)}>取消</Button>
          </div>
        </form>
      </div>
    </PageCard>
  );
}
