// 部署模板编辑器（DESIGN.md 7.4，P6）：基础信息、步骤编排器、模板参数（含批量粘贴）、堆栈运维配置（命令 + 状态检查）。
import { useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { App as AntdApp, Button, Checkbox, Input, InputNumber, Select, Skeleton } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Grid, HStack, Label, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { EmptyState, ErrorState } from "@/components/States/States";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  appsKeys,
  saveAsTemplate,
  saveTemplate,
  saveTemplateStackOps,
  useRegisteredScripts,
  useTemplate,
  useTemplateStackOps,
  type StackOpsCheck,
  type StackOpsCommand,
  type TemplateParam,
  type TemplateStep,
} from "../api";
import { StepOrchestrator } from "../sections/StepOrchestrator";
import { hasDependencyCycle, parseBulkParams } from "../util";
import s from "../apps.module.css";

const E = msg.apps.editor;
const T = msg.apps.templates;

export function TemplateEditorPage() {
  const env = useRequiredEnvId();
  const { id } = useParams<{ id?: string }>();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const canWrite = perms.has("deploy.template:write");

  const isNew = !id;
  const query = useTemplate(env, id);
  const scripts = useRegisteredScripts(env);

  const [tab, setTab] = useState("basic");
  const [name, setName] = useState("");
  const [version, setVersion] = useState("1.0.0");
  const [description, setDescription] = useState("");
  const [steps, setSteps] = useState<TemplateStep[]>([]);
  const [params, setParams] = useState<TemplateParam[]>([]);
  const [initialized, setInitialized] = useState(isNew);

  const [bulkOpen, setBulkOpen] = useState(false);
  const [bulkText, setBulkText] = useState("");

  const [opsCommands, setOpsCommands] = useState<StackOpsCommand[]>([]);
  const [opsChecks, setOpsChecks] = useState<StackOpsCheck[]>([]);
  const [opsLoaded, setOpsLoaded] = useState(false);

  const stackOpsQuery = useTemplateStackOps(env, id, query.data?.version ?? version);

  useEffect(() => {
    if (query.data && !initialized) {
      setName(query.data.name);
      setVersion(query.data.version || "1.0.0");
      setDescription(query.data.description ?? "");
      setSteps(query.data.steps ?? []);
      setParams(query.data.parameters ?? []);
      setInitialized(true);
    }
  }, [query.data, initialized]);

  useEffect(() => {
    if (stackOpsQuery.data && !opsLoaded) {
      setOpsCommands(stackOpsQuery.data.commands ?? []);
      setOpsChecks(stackOpsQuery.data.statusChecks ?? []);
      setOpsLoaded(true);
    }
  }, [stackOpsQuery.data, opsLoaded]);

  const readOnly = !canWrite || !!query.data?.readOnly || !!query.data?.sourceVersionId;

  const save = useAction(
    () => saveTemplate(env, id, { name: name.trim(), version: version.trim() || "1.0.0", description: description.trim(), steps, parameters: params }),
    {
      invalidate: [appsKeys.templates(env), ...(id ? [appsKeys.template(env, id)] : [])],
      success: E.saved,
      onSuccess: (saved) => {
        if (isNew) navigate(envHref(env, `apps/templates/${enc(saved.id)}/edit`), { replace: true });
      },
    },
  );

  const saveAs = useAction(
    () => saveAsTemplate(env, id ?? "", { name: `${name || "template"}-copy`, version }),
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      onSuccess: (created) => navigate(envHref(env, `apps/templates/${enc(created.id)}/edit`)),
    },
  );

  const saveOps = useAction(
    () =>
      saveTemplateStackOps(env, id ?? "", version, {
        templateVersion: version,
        commands: opsCommands,
        statusChecks: opsChecks,
      }),
    {
      invalidate: [appsKeys.templateStackOps(env, id ?? "", version)],
      success: E.ops.savedOps,
    },
  );

  if (!isNew && query.isLoading) {
    return (
      <Card fill>
        <div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div>
      </Card>
    );
  }
  if (!isNew && query.error) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }

  const handleSave = async () => {
    if (!name.trim()) {
      void message.error(E.required(E.name));
      setTab("basic");
      return;
    }
    if (hasDependencyCycle(steps)) {
      void message.error(E.cycleError);
      setTab("steps");
      return;
    }
    await save.mutateAsync();
  };

  const applyBulk = () => {
    const parsed = parseBulkParams(bulkText);
    if (parsed.length === 0) {
      setBulkOpen(false);
      return;
    }
    setParams((prev) => {
      const map = new Map(prev.map((p) => [p.key, p]));
      for (const row of parsed) {
        const cur = map.get(row.key);
        map.set(row.key, cur ? { ...cur, defaultValue: row.defaultValue } : { key: row.key, label: row.key, type: "string", defaultValue: row.defaultValue });
      }
      return [...map.values()];
    });
    void message.success(E.params.bulkAdded(parsed.length));
    setBulkText("");
    setBulkOpen(false);
  };

  const title = isNew ? E.newTitle : readOnly ? E.viewTitle(name || query.data?.name || "") : E.editTitle(name || query.data?.name || "");

  return (
    <Card fill>
      <CardHead
        title={title}
        line
        extra={
          readOnly && canWrite && id ? (
            <Button type="primary" loading={saveAs.isPending} onClick={() => void saveAs.mutateAsync()}>
              {T.saveAs}
            </Button>
          ) : undefined
        }
      />
      <LocalTabs
        label={E.tabs.basic}
        active={tab}
        onChange={setTab}
        items={[
          { key: "basic", label: E.tabs.basic },
          { key: "steps", label: E.tabs.steps, count: steps.length },
          { key: "params", label: E.tabs.params, count: params.length },
          { key: "ops", label: E.tabs.ops, count: opsCommands.length + opsChecks.length },
        ]}
      />
      <CardBody scroll>
        <VStack gap={16}>
          {readOnly && query.data && <Notice type="info">{E.readonlyNotice}</Notice>}

          {tab === "basic" && (
            <div className={s.formWrap}>
              <VStack gap={16}>
                <Grid cols={2}>
                  <VStack gap={4}>
                    <Label>{E.name}</Label>
                    <Input disabled={readOnly} value={name} onChange={(e) => setName(e.target.value)} />
                  </VStack>
                  <VStack gap={4}>
                    <Label>{E.version}</Label>
                    <Input disabled={readOnly} value={version} onChange={(e) => setVersion(e.target.value)} />
                  </VStack>
                </Grid>
                <VStack gap={4}>
                  <Label>{E.description}</Label>
                  <Input.TextArea disabled={readOnly} rows={4} value={description} onChange={(e) => setDescription(e.target.value)} />
                </VStack>
              </VStack>
            </div>
          )}

          {tab === "steps" && <StepOrchestrator env={env} steps={steps} onChange={setSteps} readOnly={readOnly} />}

          {tab === "params" && (
            <VStack gap={16}>
              {!readOnly && (
                <HStack>
                  <Button
                    type="primary"
                    icon={<Plus size={15} />}
                    onClick={() => setParams((prev) => [...prev, { key: "", label: "", type: "string", defaultValue: "", required: false }])}
                  >
                    {E.params.add}
                  </Button>
                  <Button onClick={() => setBulkOpen(true)}>{E.params.bulkPaste}</Button>
                </HStack>
              )}
              {params.length === 0 ? (
                <EmptyState title={E.params.empty} description={E.params.emptyDesc} />
              ) : (
                params.map((p, idx) => (
                  <div key={idx} className={s.box}>
                    <Grid cols={3}>
                      <VStack gap={4}>
                        <Label>{E.params.cols.key}</Label>
                        <Input
                          disabled={readOnly}
                          value={p.key}
                          onChange={(e) => setParams((prev) => prev.map((x, i) => (i === idx ? { ...x, key: e.target.value.trim() } : x)))}
                        />
                      </VStack>
                      <VStack gap={4}>
                        <Label>{E.params.cols.label}</Label>
                        <Input
                          disabled={readOnly}
                          value={p.label ?? ""}
                          onChange={(e) => setParams((prev) => prev.map((x, i) => (i === idx ? { ...x, label: e.target.value } : x)))}
                        />
                      </VStack>
                      <VStack gap={4}>
                        <Label>{E.params.cols.type}</Label>
                        <Select
                          disabled={readOnly}
                          value={p.type || "string"}
                          onChange={(t) => setParams((prev) => prev.map((x, i) => (i === idx ? { ...x, type: t, sensitive: t === "secret" || x.sensitive } : x)))}
                          options={Object.entries(E.params.types).map(([value, label]) => ({ value, label }))}
                        />
                      </VStack>
                    </Grid>
                    <HStack justify="between">
                      <Input
                        className={s.selectMed}
                        disabled={readOnly}
                        placeholder={E.params.cols.defaultValue}
                        value={p.defaultValue ?? ""}
                        onChange={(e) => setParams((prev) => prev.map((x, i) => (i === idx ? { ...x, defaultValue: e.target.value } : x)))}
                      />
                      <HStack>
                        <Checkbox
                          disabled={readOnly}
                          checked={!!p.required}
                          onChange={(e) => setParams((prev) => prev.map((x, i) => (i === idx ? { ...x, required: e.target.checked } : x)))}
                        >
                          {E.params.cols.required}
                        </Checkbox>
                        <Checkbox
                          disabled={readOnly}
                          checked={!!p.sensitive}
                          onChange={(e) => setParams((prev) => prev.map((x, i) => (i === idx ? { ...x, sensitive: e.target.checked } : x)))}
                        >
                          {E.params.cols.sensitive}
                        </Checkbox>
                        {!readOnly && (
                          <Button
                            size="small"
                            type="text"
                            danger
                            icon={<Trash2 size={14} />}
                            onClick={() => setParams((prev) => prev.filter((_, i) => i !== idx))}
                          />
                        )}
                      </HStack>
                    </HStack>
                  </div>
                ))
              )}
            </VStack>
          )}

          {tab === "ops" &&
            (isNew ? (
              <Notice type="info">{E.ops.needSaveFirst}</Notice>
            ) : (
              <VStack gap={20}>
                <SectionTitle
                  extra={
                    !readOnly ? (
                      <Button
                        size="small"
                        icon={<Plus size={14} />}
                        onClick={() => setOpsCommands((prev) => [...prev, { commandName: "", scriptId: "", timeoutSeconds: 300 }])}
                      >
                        {E.ops.addCommand}
                      </Button>
                    ) : undefined
                  }
                >
                  {E.ops.commandsTitle}
                </SectionTitle>
                {opsCommands.length === 0 ? (
                  <EmptyState title={E.ops.emptyCommands} />
                ) : (
                  opsCommands.map((cmd, idx) => (
                    <div key={idx} className={s.box}>
                      <Grid cols={3}>
                        <VStack gap={4}>
                          <Label>{E.ops.commandName}</Label>
                          <Input
                            disabled={readOnly}
                            value={cmd.commandName}
                            onChange={(e) => setOpsCommands((prev) => prev.map((x, i) => (i === idx ? { ...x, commandName: e.target.value } : x)))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.script}</Label>
                          <Select
                            disabled={readOnly}
                            showSearch
                            optionFilterProp="label"
                            value={cmd.scriptId || undefined}
                            onChange={(sid) => setOpsCommands((prev) => prev.map((x, i) => (i === idx ? { ...x, scriptId: sid } : x)))}
                            options={(scripts.data ?? []).map((sc) => ({ value: sc.id, label: sc.name }))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.timeout}</Label>
                          <HStack>
                            <InputNumber
                              disabled={readOnly}
                              min={5}
                              max={3600}
                              value={cmd.timeoutSeconds}
                              onChange={(n) => setOpsCommands((prev) => prev.map((x, i) => (i === idx ? { ...x, timeoutSeconds: Number(n ?? 300) } : x)))}
                            />
                            {!readOnly && (
                              <Button size="small" type="text" danger icon={<Trash2 size={14} />} onClick={() => setOpsCommands((prev) => prev.filter((_, i) => i !== idx))} />
                            )}
                          </HStack>
                        </VStack>
                      </Grid>
                    </div>
                  ))
                )}

                <SectionTitle
                  extra={
                    !readOnly ? (
                      <Button
                        size="small"
                        icon={<Plus size={14} />}
                        onClick={() => setOpsChecks((prev) => [...prev, { name: "", checkType: "http", config: { url: "" }, timeoutSeconds: 10 }])}
                      >
                        {E.ops.addCheck}
                      </Button>
                    ) : undefined
                  }
                >
                  {E.ops.checksTitle}
                </SectionTitle>
                {opsChecks.length === 0 ? (
                  <EmptyState title={E.ops.emptyChecks} />
                ) : (
                  opsChecks.map((ck, idx) => (
                    <div key={idx} className={s.box}>
                      <Grid cols={3}>
                        <VStack gap={4}>
                          <Label>{E.ops.checkName}</Label>
                          <Input
                            disabled={readOnly}
                            value={ck.name}
                            onChange={(e) => setOpsChecks((prev) => prev.map((x, i) => (i === idx ? { ...x, name: e.target.value } : x)))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.checkType}</Label>
                          <Select
                            disabled={readOnly}
                            value={ck.checkType}
                            onChange={(t) => setOpsChecks((prev) => prev.map((x, i) => (i === idx ? { ...x, checkType: t } : x)))}
                            options={Object.entries(E.ops.checkTypes).map(([value, label]) => ({ value, label }))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.checkTarget}</Label>
                          <HStack>
                            <Input
                              disabled={readOnly}
                              value={String(ck.config?.url ?? ck.config?.target ?? ck.config?.processPattern ?? "")}
                              onChange={(e) =>
                                setOpsChecks((prev) =>
                                  prev.map((x, i) => (i === idx ? { ...x, config: { ...(x.config ?? {}), target: e.target.value, url: e.target.value } } : x)),
                                )
                              }
                            />
                            {!readOnly && (
                              <Button size="small" type="text" danger icon={<Trash2 size={14} />} onClick={() => setOpsChecks((prev) => prev.filter((_, i) => i !== idx))} />
                            )}
                          </HStack>
                        </VStack>
                      </Grid>
                    </div>
                  ))
                )}

                {!readOnly && (
                  <HStack>
                    <Button type="primary" loading={saveOps.isPending} onClick={() => void saveOps.mutateAsync()}>
                      {E.ops.saveOps}
                    </Button>
                  </HStack>
                )}
              </VStack>
            ))}
        </VStack>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "apps/templates"))}>{E.back}</Button>
        {!readOnly && (
          <Button type="primary" loading={save.isPending} onClick={() => void handleSave()}>
            {E.save}
          </Button>
        )}
      </CardFoot>

      <FormModal
        open={bulkOpen}
        title={E.params.bulkTitle}
        submitText={E.params.bulkApply}
        onClose={() => setBulkOpen(false)}
        onSubmit={applyBulk}
      >
        <VStack gap={8}>
          <span className={s.muted}>{E.params.bulkHint}</span>
          <Input.TextArea rows={8} value={bulkText} onChange={(e) => setBulkText(e.target.value)} placeholder="APP_PORT=8080" />
        </VStack>
      </FormModal>
    </Card>
  );
}
