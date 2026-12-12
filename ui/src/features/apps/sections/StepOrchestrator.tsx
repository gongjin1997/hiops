// 共享步骤编排器（DESIGN.md 5.15、7.4、R1）：供部署模板与组件模板共用；按后端已注册步骤类型渲染结构化属性表单，禁止原始 JSON。
// 本环境暂不满足条件的步骤类型（没有在线执行节点、没有已登记脚本、没有容器集群）照样可以加：
// 模板先于节点上线编排是常态。步骤卡片和属性面板标出缺的条件和“去配置”，部署时由预检和执行器拦下。
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { App as AntdApp, Button, Dropdown, Input, InputNumber, Select } from "antd";
import { ArrowDown, ArrowUp, Boxes, Plus, Trash2, TriangleAlert } from "lucide-react";
import { msg } from "@/i18n";
import { Mono } from "@/components/Display/Display";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { Grid, HStack, Label, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { useComponents, useRegisteredScripts, useStepTypes, type ComponentTemplate, type TemplateStep } from "../api";
import { moveItem, stepConfigFields } from "../util";
import s from "../apps.module.css";

const S = msg.apps.editor.steps;

export interface StepOrchestratorProps {
  env: string;
  steps: TemplateStep[];
  onChange: (next: TemplateStep[]) => void;
  readOnly?: boolean;
  allowInsertComponent?: boolean;
}

export function StepOrchestrator({ env, steps, onChange, readOnly, allowInsertComponent = true }: StepOrchestratorProps) {
  const { message } = AntdApp.useApp();
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [compOpen, setCompOpen] = useState(false);

  const stepTypes = useStepTypes(env);
  const components = useComponents(env);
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

  const activeIdx = steps.length === 0 ? -1 : Math.min(selectedIdx, steps.length - 1);
  const activeStep = activeIdx >= 0 ? steps[activeIdx] : undefined;

  const addStep = (type: string, displayName: string) => {
    const nextNum = steps.length + 1;
    let key = `step-${nextNum}`;
    const used = new Set(steps.map((x) => x.key));
    while (used.has(key)) key = `step-${used.size + nextNum}`;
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

  const insertComponent = (comp: ComponentTemplate) => {
    const used = new Set(steps.map((x) => x.key));
    const added: TemplateStep[] = (comp.steps ?? []).map((st, idx) => {
      let key = st.key || `comp-${idx + 1}`;
      let n = 1;
      while (used.has(key)) {
        key = `${st.key || "step"}-${n}`;
        n += 1;
      }
      used.add(key);
      return { ...st, key, config: { ...(st.config ?? {}) }, policy: { ...(st.policy ?? {}) } };
    });
    if (added.length === 0) return;
    const next = [...steps, ...added];
    onChange(next);
    setSelectedIdx(steps.length);
    setCompOpen(false);
    void message.success(S.componentInserted(comp.name, added.length));
  };

  const updateActive = (patch: Partial<TemplateStep>) => {
    if (activeIdx < 0 || readOnly) return;
    const next = steps.map((st, i) => (i === activeIdx ? { ...st, ...patch } : st));
    onChange(next);
  };

  const updateConfig = (fieldKey: string, val: unknown) => {
    if (!activeStep || readOnly) return;
    updateActive({ config: { ...(activeStep.config ?? {}), [fieldKey]: val } });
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
    () => (scripts.data ?? []).filter((sc) => (sc.scriptStatus || sc.status) === "approved" || !sc.scriptStatus),
    [scripts.data],
  );

  const otherStepOpts = steps
    .filter((_, i) => i !== activeIdx)
    .map((st) => ({ value: st.key, label: `${st.name} (${st.key})` }));

  const configFields = activeStep ? stepConfigFields(activeStep.type) : [];

  return (
    <VStack gap={16}>
      {!readOnly && (
        <HStack>
          <Dropdown menu={{ items: libraryMenuItems }} trigger={["click"]}>
            <Button type="primary" icon={<Plus size={15} />}>
              {S.library}
            </Button>
          </Dropdown>
          {allowInsertComponent && (
            <Button icon={<Boxes size={15} />} onClick={() => setCompOpen(true)}>
              {S.fromComponent}
            </Button>
          )}
        </HStack>
      )}

      {steps.length === 0 ? (
        <EmptyState title={S.empty} description={S.emptyDesc} />
      ) : (
        <div className={s.orchGrid}>
          <div className={s.stepList}>
            {steps.map((st, idx) => (
              <div
                key={`${st.key}-${idx}`}
                role="button"
                tabIndex={0}
                className={[s.stepCard, idx === activeIdx ? s.stepCardActive : ""].join(" ")}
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
                    <div className={s.strong}>{st.name}</div>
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
              <Grid cols={2}>
                <VStack gap={4}>
                  <Label>{S.name}</Label>
                  <Input disabled={readOnly} value={activeStep.name} onChange={(e) => updateActive({ name: e.target.value })} />
                </VStack>
                <VStack gap={4}>
                  <Label>{S.key}</Label>
                  <Input disabled={readOnly} value={activeStep.key} onChange={(e) => updateActive({ key: e.target.value.trim() })} />
                </VStack>
              </Grid>

              <VStack gap={4}>
                <Label>{S.dependsOn}</Label>
                <Select
                  mode="multiple"
                  disabled={readOnly}
                  value={activeStep.dependsOn ?? []}
                  onChange={(vals) => updateActive({ dependsOn: vals })}
                  options={otherStepOpts}
                />
              </VStack>

              <SectionTitle>{S.configSection}</SectionTitle>
              <VStack gap={12}>
                {configFields.map((f) => {
                  const val = activeStep.config?.[f.key];
                  return (
                    <VStack key={f.key} gap={4}>
                      <Label>{S.fields[f.labelKey]}</Label>
                      {f.kind === "host" ? (
                        <HostPicker
                          env={env}
                          disabled={readOnly}
                          value={Array.isArray(val) ? (val as string[]) : typeof val === "string" && val ? val.split(",") : []}
                          onChange={(hosts) => updateConfig(f.key, hosts)}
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
                          onChange={(id) => updateConfig(f.key, id ?? "")}
                          options={approvedScripts.map((sc) => ({ value: sc.id, label: `${sc.name} (${sc.type || "shell"})` }))}
                        />
                      ) : (
                        <Input
                          disabled={readOnly}
                          value={typeof val === "string" ? val : ""}
                          onChange={(e) => updateConfig(f.key, e.target.value)}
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

      <FormDrawer
        open={compOpen}
        title={S.componentTitle}
        size={480}
        readOnly
        onClose={() => setCompOpen(false)}
        onSubmit={() => setCompOpen(false)}
      >
        {(components.data ?? []).length === 0 ? (
          <EmptyState title={S.componentEmpty} />
        ) : (
          <VStack gap={8}>
            {(components.data ?? []).map((comp) => (
              <div key={comp.id} className={s.stepCard}>
                <div>
                  <div className={s.strong}>{comp.name}</div>
                  <div className={s.muted}>
                    {comp.category ? `${comp.category} · ` : ""}
                    <Mono>{String(comp.steps?.length ?? 0)}</Mono>
                  </div>
                </div>
                <Button size="small" type="primary" onClick={() => insertComponent(comp)}>
                  {msg.common.ok}
                </Button>
              </div>
            ))}
          </VStack>
        )}
      </FormDrawer>
    </VStack>
  );
}
