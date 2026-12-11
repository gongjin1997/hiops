// 部署模板编排器（P6-08，DESIGN.md 5.15 & 7.4 / 07-builder-library.png & 08-builder-step.png，能力驱动步骤库 + Alt+↑/↓ 键盘重排 + 堆栈运维页签）。
import React, { useEffect, useState } from "react";
import {
  Alert,
  Button,
  CodeEditor,
  FormField,
  Icon,
  IconButton,
  Input,
  PageCard,
  Tabs,
  Tag,
  TextArea,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { useRouter } from "../../lib/router";
import { normalizeList } from "../../lib/format";

export default function TemplateEditorPage({ templateId }) {
  const { activeEnvId } = useAuth();
  const { navigate } = useRouter();
  const toast = useToast();
  const isNew = !templateId || templateId === "new";

  const [tab, setTab] = useState("steps"); // basic | steps | stack-ops
  const [name, setName] = useState("");
  const [version, setVersion] = useState("1.0.0");
  const [description, setDescription] = useState("");
  const [readOnly, setReadOnly] = useState(false);
  const [steps, setSteps] = useState([]);
  const [selectedIdx, setSelectedIdx] = useState(-1);
  const [stackOpsJson, setStackOpsJson] = useState('{"commands":[],"checks":[]}');
  const [busy, setBusy] = useState(false);

  const stepTypesQ = useQuery(
    ["deploy-step-types", activeEnvId],
    () => api.get(envPath(activeEnvId, "/deploy/step-types")),
    { enabled: Boolean(activeEnvId) },
  );
  const tplQ = useQuery(
    ["deploy-template-detail", activeEnvId, templateId],
    () => api.get(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(templateId)}`)),
    { enabled: Boolean(activeEnvId && !isNew) },
  );
  const opsQ = useQuery(
    ["deploy-template-stack-ops", activeEnvId, templateId],
    () => api.get(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(templateId)}/stack-ops`)).catch(() => ({})),
    { enabled: Boolean(activeEnvId && !isNew && tab === "stack-ops") },
  );

  useEffect(() => {
    if (tplQ.data) {
      setName(tplQ.data.name || "");
      setVersion(tplQ.data.version || "1.0.0");
      setDescription(tplQ.data.description || "");
      setReadOnly(Boolean(tplQ.data.readOnly || tplQ.data.sourceVersionId));
      setSteps(Array.isArray(tplQ.data.steps) ? tplQ.data.steps : []);
    }
  }, [tplQ.data]);

  useEffect(() => {
    if (opsQ.data && Object.keys(opsQ.data).length > 0) {
      setStackOpsJson(JSON.stringify(opsQ.data, null, 2));
    }
  }, [opsQ.data]);

  function addStep(descriptor) {
    if (readOnly) return;
    const item = {
      key: `step-${steps.length + 1}`,
      name: descriptor.displayName || descriptor.type,
      type: descriptor.type,
      config: {},
    };
    const insertAt = selectedIdx >= 0 ? selectedIdx + 1 : steps.length;
    const next = [...steps];
    next.splice(insertAt, 0, item);
    setSteps(next);
    setSelectedIdx(insertAt);
  }

  function moveStep(idx, delta) {
    const target = idx + delta;
    if (readOnly || target < 0 || target >= steps.length) return;
    const next = [...steps];
    [next[idx], next[target]] = [next[target], next[idx]];
    setSteps(next);
    setSelectedIdx(target);
  }

  function updateStep(idx, patch) {
    if (readOnly) return;
    setSteps((prev) => prev.map((s, i) => (i === idx ? { ...s, ...patch } : s)));
  }

  async function saveTemplate() {
    if (readOnly) {
      toast.warning("来自产品版本的模板为只读，请先另存为环境本地模板");
      return;
    }
    if (!name.trim()) {
      toast.warning("请填写模板名称");
      return;
    }
    setBusy(true);
    try {
      const payload = { name: name.trim(), version: version.trim() || "1.0.0", description: description.trim(), steps };
      if (isNew) {
        const created = await api.post(envPath(activeEnvId, "/deploy/templates"), payload);
        toast.success("模板已创建");
        navigate(`/console/env/${encodeURIComponent(activeEnvId)}/apps/templates/${encodeURIComponent(created.id)}/edit`, { replace: true });
      } else {
        await api.put(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(templateId)}`), payload);
        toast.success("模板已保存");
        tplQ.refetch();
      }
    } catch (err) {
      toast.error(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function saveStackOps() {
    if (isNew) {
      toast.warning("请先保存模板基础信息");
      return;
    }
    try {
      await api.put(envPath(activeEnvId, `/deploy/templates/${encodeURIComponent(templateId)}/stack-ops`), JSON.parse(stackOpsJson));
      toast.success("堆栈运维命令与状态检查配置已保存");
    } catch (err) {
      toast.error(err.message);
    }
  }

  // Alt+↑/↓ 键盘移动选中步骤 & Ctrl+S 保存（DESIGN.md 5.15）
  useEffect(() => {
    const onKey = (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") {
        e.preventDefault();
        saveTemplate();
      } else if (e.altKey && e.key === "ArrowUp" && selectedIdx > 0) {
        e.preventDefault();
        moveStep(selectedIdx, -1);
      } else if (e.altKey && e.key === "ArrowDown" && selectedIdx >= 0 && selectedIdx < steps.length - 1) {
        e.preventDefault();
        moveStep(selectedIdx, 1);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  const stepTypes = normalizeList(stepTypesQ.data);
  const currentStep = selectedIdx >= 0 ? steps[selectedIdx] : null;

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "basic", label: "基础信息" },
          { key: "steps", label: "部署步骤", count: steps.length },
          { key: "stack-ops", label: "堆栈运维" },
        ]}
        extra={(
          <>
            <Tag mono>{version}</Tag>
            {readOnly ? <Tag tone="info" icon="lock">产品版本只读</Tag> : null}
            <Button onClick={() => navigate(`/console/env/${encodeURIComponent(activeEnvId)}/apps/templates`)}>退出</Button>
            {!readOnly ? (
              <Button variant="primary" loading={busy} onClick={tab === "stack-ops" ? saveStackOps : saveTemplate}>保存</Button>
            ) : null}
          </>
        )}
      />

      {readOnly ? (
        <div style={{ padding: "12px 24px 0" }}>
          <Alert tone="info">此模板归属产品版本，原地不可修改；请返回模板列表点击“另存为本地”生成可编辑副本。</Alert>
        </div>
      ) : null}

      {tab === "basic" ? (
        <div className="scroll fill card-pad">
          <div className="form">
            <FormField label="模板名称" required><Input readOnly={readOnly} value={name} onChange={(e) => setName(e.target.value)} /></FormField>
            <FormField label="版本号" required><Input readOnly={readOnly} value={version} onChange={(e) => setVersion(e.target.value)} /></FormField>
            <FormField label="说明" optional><TextArea disabled={readOnly} value={description} onChange={(e) => setDescription(e.target.value)} /></FormField>
          </div>
        </div>
      ) : null}

      {tab === "steps" ? (
        <div className="split fill">
          <div className="pane fill card-pad scroll">
            <div style={{ display: "flex", justifyContent: "space-between", marginBottom: 12 }}>
              <strong>步骤序列（选中后支持 Alt+↑/↓ 调整顺序）</strong>
              {selectedIdx >= 0 ? <Button size="sm" variant="link" onClick={() => setSelectedIdx(-1)}>返回步骤库</Button> : null}
            </div>
            {steps.length === 0 ? (
              <div className="add-dropzone">从右侧按执行内核能力列出的步骤库点击“添加”选择第一个步骤</div>
            ) : (
              steps.map((s, idx) => (
                <div
                  key={`${s.key}-${idx}`}
                  className={`step-card ${idx === selectedIdx ? "is-on" : ""}`}
                  onClick={() => setSelectedIdx(idx)}
                >
                  <span className="tile"><Icon name="code" size={18} /></span>
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div style={{ fontWeight: 600 }}>{s.name || s.key}</div>
                    <div className="hint mono">{s.type}</div>
                  </div>
                  {!readOnly ? (
                    <div style={{ display: "flex", gap: 4 }} onClick={(e) => e.stopPropagation()}>
                      <IconButton icon="chev-left" label="上移" size="sm" disabled={idx === 0} onClick={() => moveStep(idx, -1)} />
                      <IconButton icon="chev-right" label="下移" size="sm" disabled={idx === steps.length - 1} onClick={() => moveStep(idx, 1)} />
                      <IconButton icon="trash" label="删除步骤" size="sm" onClick={() => { setSteps(steps.filter((_, i) => i !== idx)); setSelectedIdx(-1); }} />
                    </div>
                  ) : null}
                </div>
              ))
            )}
          </div>

          <div className="pane pane-right-480 scroll card-pad">
            {currentStep ? (
              <div className="col" style={{ gap: 16 }}>
                <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                  <h3 className="card-title">步骤属性 · {currentStep.type}</h3>
                  <Button size="sm" onClick={() => setSelectedIdx(-1)}>关闭属性</Button>
                </div>
                <FormField label="步骤名称" required>
                  <Input readOnly={readOnly} value={currentStep.name || ""} onChange={(e) => updateStep(selectedIdx, { name: e.target.value })} />
                </FormField>
                <FormField label="步骤标识 Key" required>
                  <Input readOnly={readOnly} value={currentStep.key || ""} onChange={(e) => updateStep(selectedIdx, { key: e.target.value })} />
                </FormField>
                <FormField label="参数配置（JSON）">
                  <CodeEditor
                    language="json"
                    readOnly={readOnly}
                    minHeight={220}
                    value={JSON.stringify(currentStep.config || currentStep.params || {}, null, 2)}
                    onChange={(val) => {
                      try {
                        updateStep(selectedIdx, { config: JSON.parse(val) });
                      } catch {
                        // wait for valid JSON
                      }
                    }}
                  />
                </FormField>
              </div>
            ) : (
              <div className="col" style={{ gap: 12 }}>
                <h3 className="card-title">可用步骤库（按已注册执行器返回）</h3>
                <p className="hint">只列出当前平台执行内核已注册的可执行步骤类型，无云资源等已停用步骤。</p>
                {stepTypes.map((st) => (
                  <div key={st.type} className="step-card" style={{ cursor: "default" }}>
                    <div style={{ flex: 1, minWidth: 0 }}>
                      <div style={{ fontWeight: 600 }}>{st.displayName || st.type}</div>
                      <div className="hint">{st.description || st.category || st.type}</div>
                    </div>
                    <Tag>{st.targetsHosts ? "主机步骤" : "平台步骤"}</Tag>
                    <Button size="sm" disabled={readOnly} onClick={() => addStep(st)}>添加</Button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      ) : null}

      {tab === "stack-ops" ? (
        <div className="scroll fill card-pad">
          <div className="form-wide">
            <Alert tone="info" className="field">在此配置该模板部署堆栈的日常运维命令（仅允许引用已批准脚本）与节点侧状态检查项。</Alert>
            <CodeEditor language="json" readOnly={readOnly} value={stackOpsJson} onChange={setStackOpsJson} />
          </div>
        </div>
      ) : null}
    </PageCard>
  );
}
