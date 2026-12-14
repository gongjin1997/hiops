// 共享步骤编排器（DESIGN.md 5.15、7.4、R1）：供部署模板与组件模板共用；按后端已注册步骤类型渲染结构化属性表单，禁止原始 JSON。
// 本环境暂不满足条件的步骤类型（没有在线执行节点、没有已登记脚本、没有容器集群）照样可以加：
// 模板先于节点上线编排是常态。步骤卡片和属性面板标出缺的条件和“去配置”，部署时由预检和执行器拦下。
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { App as AntdApp, Button, Checkbox, Dropdown, Input, InputNumber, Select } from "antd";
import { ArrowDown, ArrowUp, Boxes, Plus, Trash2, TriangleAlert } from "lucide-react";
import { msg } from "@/i18n";
import type { ComponentRecord } from "@/api/schema";
import { usePermissions } from "@/lib/auth";
import type { FieldError } from "@/lib/request/errors";
import { ComponentSQL, FileSource } from "./ComponentSource";
import { ComponentPicker } from "./ComponentPicker";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { Grid, HStack, Label, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { EmptyState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { useRegisteredScripts, useStepTypes, type TemplateStep } from "../api";
import { moveItem, stepConfigFields } from "../util";
import s from "../apps.module.css";

const C = msg.apps.components;
const S = msg.apps.editor.steps;

export interface StepOrchestratorProps {
  env: string;
  steps: TemplateStep[];
  onChange: (next: TemplateStep[]) => void;
  readOnly?: boolean;
  allowInsertComponent?: boolean;
  errors?: FieldError[];
}

export function StepOrchestrator({ env, steps, onChange, readOnly, allowInsertComponent = true, errors = [] }: StepOrchestratorProps) {
  const { message } = AntdApp.useApp();
  const [selectedIdx, setSelectedIdx] = useState<number>();
  const [compOpen, setCompOpen] = useState(false);

  const stepTypes = useStepTypes(env);
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canInsert = allowInsertComponent && !readOnly && !perms.error && perms.has("deploy.template:write");
  const scripts = useRegisteredScripts(env);

  const typeLabelMap = useMemo(() => {
    const m = new Map<string, string>();
    for (const d of stepTypes.data ?? []) m.set(d.type, d.displayName || d.type);
    return m;
  }, [stepTypes.data]);
  // 本环境暂不满足条件的类型：原因和去配置的地址
  const unmet = useMemo(() => {
    const m = new Map<string, { reason: string; fixPath?: string }>();
    for (const d of stepTypes.data ?? []) if (d.available === false) m.set(d.type, { reason: d.unavailableReason || S.unmetDefault, fixPath: d.fixPath });
    return m;
  }, [stepTypes.data]);

  const activeIdx = steps.length === 0 ? -1 : Math.min(selectedIdx ?? 0, steps.length - 1);
  const activeStep = activeIdx >= 0 ? steps[activeIdx] : undefined;

  const position = selectedIdx === undefined ? steps.length : activeIdx + 1;
  const issues = errors.flatMap(e => {
    const m = /^steps\[(\d+)\](?:\.(.+))?$/.exec(e.field);
    return m ? [{ index: Number(m[1]), path: m[2] || S.name, message: e.message }] : [];
  });

  const addStep = (type: string, displayName: string) => {
    let nextNum = steps.length + 1;
    let key = `step-${nextNum}`;
    const used = new Set(steps.map((x) => x.key));
    while (used.has(key)) key = `step-${++nextNum}`;
    const created: TemplateStep = {
      key,
      name: displayName || type,
      type,
      dependsOn: [],
      config: {},
      policy: { retryCount: 0, retryIntervalSeconds: 5, onFailure: "fail", timeoutSeconds: 600 },
    };
    const next = [...steps, created];
    onChange(next);
    setSelectedIdx(next.length - 1);
  };

  const insertComponent = (comp: ComponentRecord, added: TemplateStep[]) => {
    if (!canInsert) return;
    onChange([...steps.slice(0, position), ...added, ...steps.slice(position)]);
    setSelectedIdx(position + added.length - 1);
    setCompOpen(false);
    void message.success(S.componentInserted(comp.name, added.length));
  };

  const keyReferenced = activeStep && steps.some(st => st.dependsOn?.includes(activeStep.key));
  const updateActive = (patch: Partial<TemplateStep>) => {
    if (activeIdx < 0 || readOnly) return;
    const next = steps.map((st, i) => (i === activeIdx ? { ...st, ...patch } : st));
    onChange(next);
  };

  const updateConfig = (fieldKey: string, val: unknown) => {
    if (!activeStep || readOnly) return;
    updateActive({ config: { ...activeStep.config, [fieldKey]: val } });
  };

  const changeScript = async (id?: string) => {
    if (!activeStep || readOnly) return;
    const config = { ...activeStep.config };
    const script = approvedScripts.find(row => row.id === id);
    if (id === config.scriptId && (!config.scriptDigest || script?.sha256 === config.scriptDigest)) return;
    const keys = ["scriptId", "scriptName", "scriptDigest", "scriptType", "script", "scriptContent"];
    if (keys.some(key => config[key]) && !await confirm({
      title: C.replace, content: C.scriptChanged, okText: C.replace, warning: true,
    })) return;
    for (const key of keys) delete config[key];
    if (script) {
      config.scriptId = script.id;
      if (script.executeUser) config.execUser = script.executeUser;
    }
    updateActive({ config });
  };

  const updatePolicy = (patch: Partial<NonNullable<TemplateStep["policy"]>>) => {
    if (!activeStep || readOnly) return;
    updateActive({ policy: { ...(activeStep.policy ?? {}), ...patch } });
  };

  const libraryMenuItems = useMemo(() => {
    if (stepTypes.isLoading) return [{ key: "_loading", label: msg.common.loading, disabled: true }];
    if (stepTypes.isError) return [{ key: "_error", label: S.libraryError, onClick: () => void stepTypes.refetch() }];
    const list = (stepTypes.data ?? []).filter((d) => !d.deprecated);
    if (list.length === 0) {
      return [{ key: "_empty", label: S.libraryEmpty, disabled: true }];
    }
    const groups = new Map<string, typeof list>();
    for (const d of list) {
      const cat = d.category || "other";
      const arr = groups.get(cat) ?? [];
      arr.push(d);
      groups.set(cat, arr);
    }
    return [...groups.entries()].map(([cat, items]) => ({
      type: "group" as const,
      key: cat,
      label: S.categories[cat] ?? cat,
      children: items.map((d) => {
        const name = d.displayName || d.type;
        const available = d.available !== false;
        return {
          key: d.type,
          onClick: () => addStep(d.type, name),
          label: available ? name : (
            <div className={s.libItem}>
              <div>
                <div>{name}</div>
                <div className={s.libItemReason}>{S.unmetHint(d.unavailableReason || S.unmetDefault)}</div>
              </div>
              {d.fixPath && (
                <Link to={d.fixPath} className={s.libFixLink} onClick={(ev) => ev.stopPropagation()}>
                  {S.goConfig}
                </Link>
              )}
            </div>
          ),
        };
      }),
    }));
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [stepTypes.data, stepTypes.isLoading, stepTypes.isError, steps]);

  const approvedScripts = useMemo(
    () => (scripts.data ?? []).filter((sc) => (sc.status ?? sc.scriptStatus) === "approved" && !sc.digestMismatch),
    [scripts.data],
  );

  const otherStepOpts = steps
    .slice(0, activeIdx)
    .map((st) => ({ value: st.key, label: `${st.name} (${st.key})` }));

  const editingComponent = !allowInsertComponent || !!activeStep?.sourceComponent;
  const sql = editingComponent && activeStep?.type === "sqlTool";
  const configFields = activeStep && activeStep.type !== "startStep" && !sql ? stepConfigFields(activeStep.type) : [];

  return (
    <VStack gap={16}>
      {!readOnly && (
        <HStack>
          <Dropdown menu={{ items: libraryMenuItems }} trigger={["click"]}>
            <Button type="primary" icon={<Plus size={15} />}>
              {S.library}
            </Button>
          </Dropdown>
          {canInsert && (
            <Button icon={<Boxes size={15} />} onClick={() => setCompOpen(true)}>
              {S.fromComponent}
            </Button>
          )}
        </HStack>
      )}

      {issues.length > 0 && <Notice type="error">
        {issues.map((issue, n) => (
          <div key={n}>
            <Button type="link" size="small" onClick={() => setSelectedIdx(issue.index)}>
              {C.stepError(issue.index + 1, issue.path)}
            </Button> {issue.message}
          </div>
        ))}
      </Notice>}
      {steps.length === 0 ? (
        <EmptyState title={S.empty} description={allowInsertComponent ? S.emptyDesc : C.addSteps} />
      ) : (
        <div className={s.orchGrid}>
          <div className={s.stepList}>
            {steps.map((st, idx) => (
              <div
                key={`${st.key}-${idx}`}
                role="button"
                tabIndex={0}
                className={[s.stepCard, idx === activeIdx ? s.stepCardActive : "", st.disable && s.inactive].join(" ")}
                onClick={() => setSelectedIdx(idx)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" || e.key === " ") {
                    e.preventDefault();
                    setSelectedIdx(idx);
                  }
                }}
              >
                <HStack gap={8} nowrap>
                  <span className={s.stepIdx}>{idx + 1}</span>
                  <div className={s.stepText}>
                    <div className={s.strong}>{st.name || st.key}</div>
                    {st.sourceComponent && <div className={s.origin}>{C.origin(st.sourceComponent.name, st.sourceComponent.revision)}</div>}
                    {st.disable && <Tag>{C.stepOff}</Tag>}
                    {issues.some(issue => issue.index === idx) && <div className={s.invalid}>{issues.find(issue => issue.index === idx)?.message}</div>}
                    <div className={s.muted}>{typeLabelMap.get(st.type) ?? st.type}</div>
                    {unmet.has(st.type) && (
                      <div className={s.stepWarn}>
                        <TriangleAlert size={12} aria-hidden />
                        <span>{unmet.get(st.type)?.reason}</span>
                      </div>
                    )}
                  </div>
                </HStack>
                {!readOnly && (
                  <HStack gap={4} nowrap>
                    <Button
                      size="small"
                      type="text"
                      aria-label={S.moveUp}
                      disabled={idx === 0}
                      icon={<ArrowUp size={14} />}
                      onClick={(e) => {
                        e.stopPropagation();
                        onChange(moveItem(steps, idx, idx - 1));
                        setSelectedIdx(idx - 1);
                      }}
                    />
                    <Button
                      size="small"
                      type="text"
                      aria-label={S.moveDown}
                      disabled={idx === steps.length - 1}
                      icon={<ArrowDown size={14} />}
                      onClick={(e) => {
                        e.stopPropagation();
                        onChange(moveItem(steps, idx, idx + 1));
                        setSelectedIdx(idx + 1);
                      }}
                    />
                    <Button
                      size="small"
                      type="text"
                      danger
                      aria-label={S.remove}
                      icon={<Trash2 size={14} />}
                      onClick={(e) => {
                        e.stopPropagation();
                        const next = steps.filter((_, i) => i !== idx);
                        onChange(next);
                        setSelectedIdx(Math.max(0, Math.min(activeIdx, next.length - 1)));
                      }}
                    />
                  </HStack>
                )}
              </div>
            ))}
          </div>

          {!activeStep ? (
            <EmptyState title={S.selectTip} />
          ) : (
            <div className={s.stepPanel}>
              <SectionTitle extra={<Tag>{typeLabelMap.get(activeStep.type) ?? activeStep.type}</Tag>}>{activeStep.name}</SectionTitle>
              {unmet.has(activeStep.type) && (
                <Notice
                  type="warning"
                  title={unmet.get(activeStep.type)?.reason}
                  action={unmet.get(activeStep.type)?.fixPath ? <Link to={unmet.get(activeStep.type)!.fixPath!}>{S.goConfig}</Link> : undefined}
                >
                  {S.unmetBody}
                </Notice>
              )}
              <Checkbox checked={!!activeStep.disable} disabled={readOnly} onChange={e => updateActive({ disable: e.target.checked })}>
                {C.disabledStep}
              </Checkbox>
              <Grid cols={2}>
                <VStack gap={4}>
                  <Label>{S.name}</Label>
                  <Input aria-label={S.name} disabled={readOnly} value={activeStep.name} onChange={(e) => updateActive({ name: e.target.value })} />
                </VStack>
                <VStack gap={4}>
                  <Label>{S.key}</Label>
                  <Input aria-label={S.key} disabled={readOnly || !!activeStep.sourceComponent || keyReferenced}
                    title={keyReferenced ? C.lockedKeys : undefined} value={activeStep.key} onChange={(e) => updateActive({ key: e.target.value.trim() })} />
                </VStack>
              </Grid>

              <VStack gap={4}>
                <Label>{S.dependsOn}</Label>
                <Select
                  mode="multiple"
                  aria-label={S.dependsOn}
                  disabled={readOnly}
                  value={activeStep.dependsOn ?? []}
                  onChange={(vals) => updateActive({ dependsOn: vals })}
                  options={otherStepOpts}
                />
              </VStack>

              {(!!configFields.length || sql) && <SectionTitle>{S.configSection}</SectionTitle>}
              {sql && <ComponentSQL key={activeIdx} env={env} config={activeStep.config ?? {}} readOnly={readOnly}
                update={config => updateActive({ config })} />}
              <VStack gap={12}>
                {configFields.map((f) => {
                  const config = activeStep.config ?? {};
                  const file = activeStep.type === "sendFile";
                  const key = file && f.key === "sourcePath" ? ("sourcePath" in config ? "sourcePath" : "filePath")
                    : file && f.key === "targetPath" && "path" in config ? "path"
                    : f.kind === "host" && "hostInfos" in config ? "hostInfos" : f.key;
                  const val = config[key];
                  const replaceFile = editingComponent && file && f.key === "sourcePath" &&
                    ("kittingFile" in config || "sourcePath" in config || "content" in config || "path" in config);
                  return (
                    <VStack key={f.key} gap={4}>
                      <Label>{S.fields[f.labelKey]}</Label>
                      {replaceFile ? (
                        <FileSource key={activeIdx} config={config} readOnly={readOnly} update={next => updateActive({ config: next })} />
                      ) : f.kind === "host" ? (
                        <HostPicker
                          env={env}
                          disabled={readOnly}
                          value={Array.isArray(val) ? (val as string[]) : typeof val === "string" && val ? [val] : []}
                          onChange={(hosts) => updateConfig(key, hosts)}
                          valueKey="hostName"
                        />
                      ) : f.kind === "method" ? (
                        <Select
                          disabled={readOnly}
                          className={s.selectShort}
                          value={typeof val === "string" && val ? val : "POST"}
                          onChange={(m) => updateConfig(f.key, m)}
                          options={["GET", "POST", "PUT", "DELETE"].map((m) => ({ value: m, label: m }))}
                        />
                      ) : f.kind === "port" ? (
                        <InputNumber
                          disabled={readOnly}
                          min={1}
                          max={65535}
                          value={typeof val === "number" ? val : undefined}
                          onChange={(n) => updateConfig(f.key, n ?? undefined)}
                        />
                      ) : f.kind === "script" ? (
                        <Select
                          disabled={readOnly}
                          showSearch
                          allowClear
                          optionFilterProp="label"
                          value={typeof val === "string" ? val : undefined}
                          aria-label={S.fields.scriptId}
                          onSelect={(id) => void changeScript(id)}
                          onClear={() => void changeScript()}
                          options={approvedScripts.map((sc) => ({ value: sc.id, label: `${sc.scriptName || sc.name} (${sc.type || "shell"})` }))}
                        />
                      ) : (
                        <Input
                          disabled={readOnly}
                          value={typeof val === "string" ? val : ""}
                          aria-label={S.fields[f.labelKey]}
                          onChange={(e) => updateConfig(key, e.target.value)}
                        />
                      )}
                    </VStack>
                  );
                })}
              </VStack>

              <SectionTitle>{S.policySection}</SectionTitle>
              <Grid cols={2}>
                <VStack gap={4}>
                  <Label>{S.retryCount}</Label>
                  <InputNumber
                    disabled={readOnly}
                    min={0}
                    max={10}
                    value={activeStep.policy?.retryCount ?? 0}
                    onChange={(n) => updatePolicy({ retryCount: Number(n ?? 0) })}
                  />
                </VStack>
                <VStack gap={4}>
                  <Label>{S.retryInterval}</Label>
                  <InputNumber
                    disabled={readOnly}
                    min={1}
                    max={300}
                    value={activeStep.policy?.retryIntervalSeconds ?? 5}
                    onChange={(n) => updatePolicy({ retryIntervalSeconds: Number(n ?? 5) })}
                  />
                </VStack>
                <VStack gap={4}>
                  <Label>{S.timeout}</Label>
                  <InputNumber
                    disabled={readOnly}
                    min={10}
                    max={86400}
                    value={activeStep.policy?.timeoutSeconds ?? 600}
                    onChange={(n) => updatePolicy({ timeoutSeconds: Number(n ?? 600) })}
                  />
                </VStack>
                <VStack gap={4}>
                  <Label>{S.onFailure}</Label>
                  <Select
                    disabled={readOnly}
                    value={activeStep.policy?.onFailure === "continue" ? "continue" : "fail"}
                    onChange={(v) => updatePolicy({ onFailure: v })}
                    options={[
                      { value: "fail", label: S.onFailureFail },
                      { value: "continue", label: S.onFailureContinue },
                    ]}
                  />
                </VStack>
              </Grid>
            </div>
          )}
        </div>
      )}

      {canInsert && compOpen && <ComponentPicker env={env} steps={steps} position={position}
        insert={insertComponent} close={() => setCompOpen(false)} />}
    </VStack>
  );
}
