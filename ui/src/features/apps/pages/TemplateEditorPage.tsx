// 部署模板编辑器（DESIGN.md 7.4，P6）：基础信息、步骤编排器、模板参数（含批量粘贴）、堆栈运维配置（命令 + 状态检查）。
// 基础信息页两栏（D25）：右边是模板概况（步骤、参数、运维的数量，缺执行条件的步骤）和接下来要做的事，点一下就切到对应页签。
import { useEffect, useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { App as AntdApp, Button, Form, Input, InputNumber, Select, Skeleton } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Descriptions } from "@/components/Info/Info";
import { Grid, HStack, Label, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { AsideSection, FormColumns, FormModal, NumberedSteps, useUnsavedGuard } from "@/components/Overlay/Forms";
import { EmptyState, ErrorState } from "@/components/States/States";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { useNavigation, usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatTime } from "@/lib/format";
import { errorText, useAction } from "@/lib/query/action";
import { apiSaveError } from "../apiStep/input";
import { useApiStep } from "../apiStep/useApiStep";
import { useConfigUpdates } from "../configUpdates";
import { remainingIssues } from "../stepInputs";
import { isApiError, type FieldError } from "@/lib/request/errors";
import { enc } from "@/lib/request/client";
import {
  appsKeys,
  saveTemplateStackOps,
  useRegisteredScripts,
  useStepTypes,
  useTemplateStackOps,
  type StackOpsCheck,
  type StackOpsCommand,
  type TemplateParam,
  type TemplateStep,
} from "../api";
import { common, copyIssue } from "../commonStep/plan";
import G from "../commonStep/messages.json";
import { StepOrchestrator } from "../sections/StepOrchestrator";
import { hasDependencyCycle } from "../util";
import { ParameterFields } from "../sections/ParameterFields";
import { parameterError } from "../parameters";
import P from "../parameterMessages.json";
import { useConfirm } from "@/components/Overlay/Confirm";
import { CopyText } from "@/components/Display/Display";
import { createVersion, hasCommon as containsCommon, useAppId, useIntent, versionHref } from "../versions/requests";
import { useSelection, useTemplate } from "../versions/editor";
import { ImportVersion } from "../versions/importVersion/ImportVersion";
import { downloadVersion, VersionDialog, VersionSelect, VersionTable, type VersionFields } from "../versions/VersionControls";
import L from "../versions/messages.json";
import s from "../apps.module.css";

const T = msg.apps.templates;

export function TemplateEditorPage() {
  const env = useRequiredEnvId();
  const { id } = useParams();
  const { version, revision } = useSelection();
  const app = useAppId(env);
  return <TemplateEditor key={JSON.stringify([env, app, id, version, revision])} env={env} id={id} />;
}

function TemplateEditor({ env, id }: { env: string; id?: string }) {
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const nav = useNavigation(env);
  const { message } = AntdApp.useApp();
  const canWrite = !perms.error && perms.has("deploy.template:write");

  const isNew = !id;
  const query = useTemplate(env, id);
  const { saveTemplate, saveAsTemplate } = query;
  const E = { ...msg.apps.editor, readonlyNotice: query.readonlyNotice ?? msg.apps.editor.readonlyNotice };
  const confirm = useConfirm();
  const scripts = useRegisteredScripts(env);
  const stepTypes = useStepTypes(env);

  const [tab, setTab] = useState("basic");
  const [name, setName] = useState("");
  const [version, setVersion] = useState("1.0.0");
  const [description, setDescription] = useState("");
  const [stepsDirty, setInserted] = useState(false);
  const [stepErrors, setStepErrors] = useState<FieldError[]>([]);
  const [steps, setSteps] = useState<TemplateStep[]>([]);
  const [params, setParams] = useState<TemplateParam[]>([]);
  const [initialized, setInitialized] = useState(isNew);

  const [converted, setConverted] = useState(false);
  const [copyOpen, setCopyOpen] = useState(false);
  const hasCommon = steps.some(common);
  const [paramsDirty, setParamsDirty] = useState(false);

  const [opsCommands, setOpsCommands] = useState<StackOpsCommand[]>([]);
  const [opsChecks, setOpsChecks] = useState<StackOpsCheck[]>([]);
  const [opsLoaded, setOpsLoaded] = useState(false);

  const [opsOriginal, setOpsOriginal] = useState("");
  const opsDirty = opsLoaded && opsOriginal !== JSON.stringify([opsCommands, opsChecks]);
  const stackOpsQuery = useTemplateStackOps(env, query.frozen ? undefined : id, query.data?.version ?? "");
  const [branchOpen, setBranchOpen] = useState(false);
  const intent = useIntent();
  const [branchError, setBranchError] = useState<unknown>();
  const [previousBranch, setPreviousBranch] = useState<VersionFields>();
  const [basicDirty, setBasicDirty] = useState(false);
  const [basicError, setBasicError] = useState("");

  useEffect(() => {
    if (query.data && !initialized) {
      setName(query.data.name);
      setVersion(query.data.version);
      setDescription(query.data.description ?? "");
      setSteps(query.data.steps ?? []);
      setParams(query.data.parameters ?? []);
      setInitialized(true);
    }
  }, [query.data, initialized]);

  useEffect(() => {
    if (stackOpsQuery.data && !opsLoaded) {
      setOpsOriginal(JSON.stringify([stackOpsQuery.data.commands ?? [], stackOpsQuery.data.statusChecks ?? []]));
      setOpsCommands(stackOpsQuery.data.commands ?? []);
      setOpsChecks(stackOpsQuery.data.statusChecks ?? []);
      setOpsLoaded(true);
    }
  }, [stackOpsQuery.data, opsLoaded]);

  const readOnly = !canWrite || !!query.data?.readOnly || !!query.data?.sourceVersionId ||
    ((hasCommon || converted) && (!id || query.data?.id !== id || nav.data?.environmentId !== env));
  const configState = useConfigUpdates(env, steps, JSON.stringify(["template", id, version]), stepTypes.isError ? undefined : stepTypes.data, readOnly);
  const apiState = useApiStep({ env, steps, registry: stepTypes.isError ? undefined : stepTypes.data,
    scope: JSON.stringify(["template", id, version]), readOnly, editing: tab === "steps" });
  const unmetCount = useMemo(() => {
    const unmet = new Set((stepTypes.data ?? []).filter((d) => d.available === false).map((d) => d.type));
    return steps.filter((st) => unmet.has(st.type)).length;
  }, [stepTypes.data, steps]);

  const save = useAction(
    (copyName?: string) => {
      // V1 的旧模板 GET 不是完整原件。转换后的草稿只新建本地副本，绝不 PUT 回旧记录。
      if (readOnly || hasCommon || converted !== !!copyName) throw new Error(G.locked);
      return saveTemplate(env, converted ? undefined : id, {
        name: copyName || name.trim(), version: version.trim() || "1.0.0", description: description.trim(), steps, parameters: params,
      }).catch(err => { throw apiSaveError(err, steps); });
    },
    {
      invalidate: [appsKeys.templates(env), ...(id ? [appsKeys.template(env, id)] : [])],
      success: E.saved,
      errorToast: false,
      onSuccess: (saved) => {
        query.accept(saved);
        setBasicDirty(false);
        setBasicError("");
        setName(saved.name);
        setDescription(saved.description ?? "");
        if (saved.steps) setSteps(saved.steps);
        setInserted(false);
        setParamsDirty(false);
        setParams(saved.parameters ?? []);
        if (isNew) navigate(envHref(env, `apps/templates/${enc(saved.id)}/edit`), { replace: true });
      },
    },
  );

  const branch = useAction(async (fields: VersionFields) => {
    if (!id || !query.data || !query.canBranch || !query.expectedRevision || opsDirty || containsCommon(steps))
      throw new Error(L.unverified);
    const edit = { ...fields, name: name.trim(), steps, parameters: params,
      baseVersion: query.data.version, expectedRevision: query.expectedRevision };
    return createVersion(env, id, edit, intent.key(env, id, edit)).catch(err => { throw apiSaveError(err, steps); });
  }, {
    invalidate: [appsKeys.templates(env), appsKeys.template(env, id ?? "")], success: L.branchSuccess, errorToast: false,
    onSuccess: () => { setParamsDirty(false); setBranchOpen(false); intent.reset(); },
  });
  const switched = branch.isSuccess ? branch.data : undefined;
  useEffect(() => {
    if (switched) navigate(versionHref(env, switched.id, switched.version), { replace: true });
  }, [switched, env, navigate]);
  const inserted = !switched && (stepsDirty || basicDirty || opsDirty || branchOpen);

  const dirty = inserted || paramsDirty;
  useUnsavedGuard(dirty && !save.isPending);
  // 等待草稿状态和离开保护同步，快速返回的创建请求也无需二次确认。
  const createdId = converted && save.isSuccess && !dirty ? save.data.id : undefined;
  useEffect(() => {
    if (createdId) navigate(envHref(env, `apps/templates/${enc(createdId)}/edit`), { replace: true });
  }, [createdId, env, navigate]);

  const saveAs = useAction(
    () => saveAsTemplate(env, id ?? "", { name: `${name || "template"}-copy`, version })
      .catch(err => { throw apiSaveError(err, steps); }),
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      errorToast: false,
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
      onSuccess: (saved) => {
        setOpsCommands(saved.commands ?? []);
        setOpsChecks(saved.statusChecks ?? []);
        setOpsOriginal(JSON.stringify([saved.commands ?? [], saved.statusChecks ?? []]));
      },
    },
  );

  const busy = save.isPending || saveAs.isPending || branch.isPending || saveOps.isPending;
  const reject = (err: unknown) => {
    apiState.rejected(err);
    if (!isApiError(err)) return;
    if (err.fieldErrors.some(e => e.field.startsWith("parameters"))) setTab("params");
    else if (err.fieldErrors.some(e => e.field.startsWith("steps"))) setTab("steps");
    else if (err.fieldErrors.length) setTab("basic");
  };

  if (!isNew && (query.isLoading || (query.data && !initialized))) {
    return (
      <Card fill>
        <div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div>
      </Card>
    );
  }
  if (!isNew && query.error) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }

  const changeParameters = (next: TemplateParam[]) => {
    setBranchError(undefined);
    setParams(next);
    setParamsDirty(true);
    if (save.isError) save.reset();
  };

  const handleSave = (copyName?: string) => {
    if (readOnly || hasCommon || save.isPending) return;
    setStepErrors([]);
    if (!name.trim()) {
      void message.error(E.required(E.name));
      setTab("basic");
      return;
    }
    const problem = converted && copyIssue(steps, stepTypes.isError ? undefined : stepTypes.data, params);
    if (problem) {
      setCopyOpen(false);
      void message.error(problem);
      setTab("steps");
      return;
    }
    if (hasDependencyCycle(steps)) {
      void message.error(E.cycleError);
      setTab("steps");
      return;
    }
    if (busy || readOnly) return;
    if (query.common && containsCommon(steps)) { void message.error(L.common); return; }
    const errors = [...configState.validate(params, false), ...apiState.validate(params)];
    if (!errors.length && id && !query.common) {
      void confirm({ title: name + " · " + version, content: L.overwrite, warning: true, okText: L.confirm })
        .then(ok => { if (ok) save.mutate(undefined, { onError: reject }); });
      return;
    }
    if (errors.length) {
      if (save.isError) save.reset();
      setStepErrors(errors);
      setTab("steps");
      return;
    }
    if (converted && !copyName) { setCopyOpen(true); return; }
    setCopyOpen(false);
    save.mutate(copyName, { onError: err => {
      apiState.rejected(err);
      if (isApiError(err) && err.fieldErrors.some(e => e.field.startsWith("parameters"))) setTab("params");
      else if (isApiError(err) && err.fieldErrors.some(e => e.field.startsWith("steps"))) setTab("steps");
    } });
  };

  const select = (value: string) => {
    if (!id || busy) return;
    if (value === version && !query.frozen && query.stale) void reload();
    else if (value === version && !query.frozen) setTab("basic");
    else navigate(versionHref(env, id, value));
  };
  const openBranch = () => {
    if (!query.canBranch || busy) return;
    if (opsDirty) { setTab("ops"); void message.error(L.opsDirty); return; }
    if (!name.trim()) { setTab("basic"); setBasicError(E.required(E.name)); return; }
    if (hasDependencyCycle(steps)) { setTab("steps"); void message.error(E.cycleError); return; }
    if (!readOnly) {
      const errors = [...configState.validate(params, false), ...apiState.validate(params)];
      if (errors.length) { save.reset(); setStepErrors(errors); setTab("steps"); return; }
    }
    setBranchError(undefined);
    branch.reset();
    setBranchOpen(true);
  };
  const markBasic = () => {
    setBasicDirty(true);
    setBasicError("");
    setBranchError(undefined);
    if (save.isError) save.reset();
  };
  const reload = async () => {
    if (busy || query.common) return;
    if (dirty && !await confirm({ title: L.retry, content: L.reloadQuestion, okText: L.discardRead,
      cancelText: msg.common.continueEditing, warning: true })) return;
    setInitialized(false);
    setOpsLoaded(false);
    setInserted(false);
    setParamsDirty(false);
    setBasicDirty(false);
    setStepErrors([]);
    setBranchError(undefined);
    setPreviousBranch(undefined);
    save.reset();
    branch.reset();
    query.refetch();
  };
  const conflict = query.stale || [save.error, branchError].some(e => isApiError(e) && e.status === 409);
  const fieldError = (key: string) => isApiError(save.error) ? save.error.fieldErrors.find(f => f.field === key)?.message : undefined;
  const title = isNew ? E.newTitle : readOnly ? E.viewTitle(name || query.data?.name || "") : E.editTitle(name || query.data?.name || "");

  return (
    <Card fill>
      <CardHead
        title={title}
        sub={dirty ? msg.common.unsavedChanges : undefined}
        line
        extra={
          readOnly && canWrite && id && !hasCommon ? (
            <Button type="primary" loading={saveAs.isPending} onClick={() => saveAs.mutate()}>
              {T.saveAs}
            </Button>
          ) : undefined
        }
      />
      <LocalTabs
        label={E.tabs.basic}
        active={tab}
        onChange={setTab}
        extra={id && <>
          <VersionSelect list={query.list} version={version} onChange={select} disabled={busy} frozen={query.frozen} />
          {query.canBranch && !containsCommon(steps) &&
            <Button onClick={openBranch} disabled={busy || (!readOnly && (configState.unavailable || configState.busy || !!apiState.warning))}>
              {L.branch}
            </Button>}
        </>}
        items={[
          { key: "basic", label: E.tabs.basic },
          { key: "steps", label: E.tabs.steps, count: steps.length },
          { key: "params", label: E.tabs.params, count: params.length },
          { key: "ops", label: E.tabs.ops, count: opsLoaded ? opsCommands.length + opsChecks.length : undefined },
          ...(id ? [{ key: "versions", label: L.title, count: query.list.data?.items.length }] : []),
        ]}
      />
      <CardBody scroll>
        <VStack gap={16}>
          {hasCommon && <Notice type="warning">{G.locked}</Notice>}
          {converted && !hasCommon && <Notice>{G.copyHelp}</Notice>}
          {readOnly && query.data && <Notice type="info">{canWrite && !hasCommon ? E.readonlyNotice : P.readonly}</Notice>}
          {!readOnly && tab !== "steps" && apiState.warning && <Notice type="warning">{apiState.warning}</Notice>}
          {!readOnly && configState.warning && <Notice type="warning">{configState.warning}</Notice>}
          {apiState.hasApi && save.isError && !(isApiError(save.error) && save.error.fieldErrors.some(f => f.field.startsWith("steps["))) &&
            <Notice type="error">{errorText(save.error)}</Notice>}
          {!!saveAs.error && <Notice type="error">{parameterError(saveAs.error)}</Notice>}

          {id && !query.expectedRevision && !query.common && !dirty && <Notice type="warning" action={
            <LinkButton onClick={() => void reload()}>{L.retry}</LinkButton>
          }>{query.list.error ? errorText(query.list.error) : L.unverified}</Notice>}
          {conflict && !query.common && <Notice type="warning" action={
            <LinkButton onClick={() => void reload()}>{L.retry}</LinkButton>
          }>{L.stale}</Notice>}
          {query.common && <Notice type="info">{L.common}</Notice>}
          {!apiState.hasApi && !!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          {!!branchError && !branchOpen && <Notice type="error">{errorText(branchError)}</Notice>}
          {id && tab === "versions" && query.data && query.canBranch && !readOnly && !converted && !containsCommon(steps) &&
            <ImportVersion env={env} record={query.data} list={query.list} dirty={dirty} disabled={busy || query.stale}
              reload={() => void reload()} />}
          {id && tab === "versions" && <VersionTable list={query.list} onView={select}
            onExport={row => void downloadVersion(env, id, row.version, row.revision).catch(err => message.error(errorText(err)))} />}
          {id && branchOpen && query.canBranch && <VersionDialog list={query.list} description={description}
            previous={previousBranch} onEdit={() => { if (branch.isError) branch.reset(); }}
            pending={branch.isPending} error={branch.error} onClose={() => { setBranchOpen(false); setPreviousBranch(undefined); }}
            onSubmit={fields => {
              if (!busy) branch.mutate(fields, { onError: err => {
                setBranchError(err);
                reject(err);
                if (isApiError(err) && err.fieldErrors.some(f => /^(steps|parameters)/.test(f.field))) {
                  setPreviousBranch(fields);
                  save.reset();
                  setStepErrors(err.fieldErrors);
                  setBranchOpen(false);
                }
              } });
            }} />}

          {tab === "basic" && (
            <FormColumns
              aside={
                <>
                  <AsideSection title={E.overview.title}>
                    <Descriptions
                      columns={2}
                      items={[
                        { label: E.overview.steps, value: E.overview.count(steps.length) },
                        { label: E.overview.params, value: E.overview.count(params.length) },
                        { label: E.overview.ops, value: isNew || opsLoaded ? E.overview.count(opsCommands.length + opsChecks.length) : msg.common.empty },
                        { label: E.overview.source, value: query.product ? E.overview.sourceVersion : E.overview.sourceLocal },
                        ...(query.data?.sourceVersionId ? [{ label: L.source, value: <CopyText value={query.data.sourceVersionId} />, span: "all" as const }] : []),
                        ...(query.data?.revision ? [{ label: L.revision, value: <CopyText value={query.data.revision} />, span: "all" as const }] : []),
                        ...(query.data?.updatedAt ? [{ label: E.overview.updatedAt, value: formatTime(query.data.updatedAt), span: "all" as const }] : []),
                      ]}
                    />
                    {unmetCount > 0 && (
                      <Notice type="warning" action={<LinkButton onClick={() => setTab("steps")}>{E.overview.goSteps}</LinkButton>}>
                        {E.overview.unmet(unmetCount)}
                      </Notice>
                    )}
                  </AsideSection>
                  {!readOnly && (
                    <AsideSection title={E.overview.next}>
                      <NumberedSteps
                        items={[
                          { key: "steps", title: <LinkButton onClick={() => setTab("steps")}>{E.tabs.steps}</LinkButton>, detail: E.overview.nextSteps },
                          { key: "params", title: <LinkButton onClick={() => setTab("params")}>{E.tabs.params}</LinkButton>, detail: E.overview.nextParams },
                          { key: "ops", title: <LinkButton onClick={() => setTab("ops")}>{E.tabs.ops}</LinkButton>, detail: E.overview.nextOps },
                        ]}
                      />
                    </AsideSection>
                  )}
                </>
              }
            >
              <Grid cols={2}>
                <VStack gap={4}>
                  <Label required={!readOnly}>{E.name}</Label>
                  <Input aria-label={E.name} disabled={readOnly || busy} value={name}
                    onChange={e => { markBasic(); setName(e.target.value); }} />
                  {(basicError || fieldError("name")) && <Notice type="error">{basicError || fieldError("name")}</Notice>}
                </VStack>
                <VStack gap={4}>
                  <Label optional={isNew}>{E.version}</Label>
                  <Input aria-label={E.version} disabled={!isNew || readOnly || busy} value={version}
                    onChange={e => { markBasic(); setVersion(e.target.value); }} />
                  {fieldError("version") && <Notice type="error">{fieldError("version")}</Notice>}
                </VStack>
              </Grid>
              <VStack gap={4}>
                <Label optional={!readOnly}>{E.description}</Label>
                <Input.TextArea aria-label={E.description} disabled={readOnly || busy} rows={4} value={description}
                  onChange={e => { markBasic(); setDescription(e.target.value); }} />
                {fieldError("description") && <Notice type="error">{fieldError("description")}</Notice>}
              </VStack>
            </FormColumns>
          )}

          {tab === "steps" && <StepOrchestrator env={env}
            addHostParam={!readOnly && !busy && !hasCommon && !converted && nav.data?.environmentId === env
              ? param => changeParameters([...params, param]) : undefined}
            onConvert={!readOnly && !save.isPending && id && query.data?.id === id ? next => {
              setSteps(next);
              setConverted(true);
              setInserted(true);
              setStepErrors([]);
              if (save.isError) save.reset();
            } : undefined} steps={steps} params={params} configState={configState} apiState={apiState} readOnly={readOnly || save.isPending}
            errors={isApiError(save.error) ? save.error.fieldErrors : stepErrors}
            onChange={next => {
              setInserted(true);
              setStepErrors(remainingIssues(isApiError(save.error) ? save.error.fieldErrors : stepErrors, steps, next));
              if (save.isError) save.reset();
              setSteps(next);
            }} />}

          {tab === "params" && <ParameterFields env={env} params={params} readOnly={readOnly || save.isPending}
            error={save.error ?? branchError} onChange={changeParameters} />}

          {tab === "ops" &&
            (converted ? <Notice>{G.operation}</Notice> : isNew ? (
              <Notice type="info">{E.ops.needSaveFirst}</Notice>
            ) : (
              <VStack gap={20}>
              {query.frozen ? <Notice>{L.ops}</Notice> :
              stackOpsQuery.error ? <ErrorState error={stackOpsQuery.error} onRetry={() => void stackOpsQuery.refetch()} /> :
              !opsLoaded ? <Skeleton active /> :
              <VStack gap={20} inert={busy}>
                <Notice>{L.ops}</Notice>
                <SectionTitle
                  extra={
                    !readOnly && !query.common ? (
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
                            disabled={readOnly || query.common}
                            value={cmd.commandName}
                            onChange={(e) => setOpsCommands((prev) => prev.map((x, i) => (i === idx ? { ...x, commandName: e.target.value } : x)))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.script}</Label>
                          <Select
                            disabled={readOnly || query.common}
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
                              disabled={readOnly || query.common}
                              min={5}
                              max={3600}
                              value={cmd.timeoutSeconds}
                              onChange={(n) => setOpsCommands((prev) => prev.map((x, i) => (i === idx ? { ...x, timeoutSeconds: Number(n ?? 300) } : x)))}
                            />
                            {!readOnly && !query.common && (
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
                    !readOnly && !query.common ? (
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
                            disabled={readOnly || query.common}
                            value={ck.name}
                            onChange={(e) => setOpsChecks((prev) => prev.map((x, i) => (i === idx ? { ...x, name: e.target.value } : x)))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.checkType}</Label>
                          <Select
                            disabled={readOnly || query.common}
                            value={ck.checkType}
                            onChange={(t) => setOpsChecks((prev) => prev.map((x, i) => (i === idx ? { ...x, checkType: t } : x)))}
                            options={Object.entries(E.ops.checkTypes).map(([value, label]) => ({ value, label }))}
                          />
                        </VStack>
                        <VStack gap={4}>
                          <Label>{E.ops.checkTarget}</Label>
                          <HStack>
                            <Input
                              disabled={readOnly || query.common}
                              value={String(ck.config?.url ?? ck.config?.target ?? ck.config?.processPattern ?? "")}
                              onChange={(e) =>
                                setOpsChecks((prev) =>
                                  prev.map((x, i) => (i === idx ? { ...x, config: { ...(x.config ?? {}), target: e.target.value, url: e.target.value } } : x)),
                                )
                              }
                            />
                            {!readOnly && !query.common && (
                              <Button size="small" type="text" danger icon={<Trash2 size={14} />} onClick={() => setOpsChecks((prev) => prev.filter((_, i) => i !== idx))} />
                            )}
                          </HStack>
                        </VStack>
                      </Grid>
                    </div>
                  ))
                )}

                {!readOnly && !query.common && (
                  <HStack justify="end">
                    {opsDirty && <Button onClick={() => void confirm({ title: L.discard, content: msg.common.leaveBody,
                      okText: L.discard, warning: true }).then(ok => { if (ok) setOpsLoaded(false); })}>{L.discard}</Button>}
                    <Button type="primary" loading={saveOps.isPending} onClick={() => !busy && saveOps.mutate()}>
                      {E.ops.saveOps}
                    </Button>
                  </HStack>
                )}
              </VStack>}
              </VStack>
            ))}
        </VStack>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "apps/templates"))}>{E.back}</Button>
        {!readOnly && (
          <Button type="primary" aria-label={converted ? G.copy : E.save} disabled={hasCommon || configState.unavailable || configState.busy || !!apiState.warning} loading={save.isPending} onClick={() => void handleSave()}>
            {converted ? G.copy : E.save}
          </Button>
        )}
      </CardFoot>
      {converted && copyOpen && !readOnly && !hasCommon && <SaveCopy original={query.data?.name ?? name}
        onClose={() => setCopyOpen(false)} onSave={handleSave} />}

    </Card>
  );
}

function SaveCopy({ original, onClose, onSave }: { original: string; onClose: () => void; onSave: (name: string) => void }) {
  const [form] = Form.useForm<{ name: string }>();
  return (
    <FormModal open title={G.copyTitle} onClose={onClose} onSubmit={() => form.submit()} submitText={G.copy}>
      <VStack gap={16}>
        <Notice>{G.copyHelp}</Notice>
        <Form form={form} layout="vertical" onFinish={v => onSave(v.name.trim())}>
          <Form.Item name="name" label={G.copyName} rules={[{ required: true, whitespace: true, message: G.distinct },
            { validator: (_, v?: string) => v?.trim() === original.trim() ? Promise.reject(new Error(G.distinct)) : Promise.resolve() }]}>
            <Input />
          </Form.Item>
        </Form>
      </VStack>
    </FormModal>
  );
}
