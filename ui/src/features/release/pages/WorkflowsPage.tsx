// 编排流程（DESIGN.md 7.14，P6-07）：运行记录与编排模板双页签、有向无环图依赖编辑器（带客户端环检测 ISS-03）、一键启动编排。
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Input, Select } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Field, Grid, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useQueryClient } from "@tanstack/react-query";
import { useMe, useNavigation, usePermissions } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { useEnvironments } from "@/lib/env";
import { context, current, matches, reason, resolveProject, type Session } from "../flowProjects/lookup";
import { ProjectSelect } from "../flowProjects/ProjectSelect";
import M from "../flowProjects/messages.json";
import D from "../deploySteps/messages.json";
import { DeployFields } from "../deploySteps/Fields";
import { blank, graphOK, issue as releaseIssue, recheck, sameSteps } from "../deploySteps/model";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  releaseKeys,
  saveWorkflowTemplate,
  startWorkflowRun,
  useWorkflows,
  type FlowNode,
  type FlowRunRow,
  type FlowTemplateRow,
} from "../api";
import { flowStateTone, hasWorkflowCycle, isValidSlug } from "../util";
import s from "../release.module.css";

const W = msg.release.workflows;
const ST = msg.release.status;

export function WorkflowsPage({ tab = "runs" }: { tab?: "runs" | "templates" }) {
  const env = useRequiredEnvId();
  const nav = useNavigation(env);
  const me = useMe();
  const envs = useEnvironments();
  const session = !me.error && !nav.error && !envs.error && context(env, nav.data, me.data, envs.data);
  if (!session) return <Notice>{nav.isLoading || me.isLoading || envs.isLoading ? msg.common.loading : M.unavailable}</Notice>;
  return <Workspace key={session.key} tab={tab} session={session} />;
}

function Workspace({ session, tab }: { session: Session; tab: "templates" | "runs" }) {
  const { env } = session;
  const client = useQueryClient();
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();
  const list = useListState();

  const canWrite = perms.has("flow.workflow:write");
  const canExec = perms.has("flow.workflow:execute");

  const query = useWorkflows(env, session.key);
  const [issue, setIssue] = useState<{ index?: number; text: string }>();
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  const panel = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => () => request.current?.abort(), []);
  useLayoutEffect(() => {
    if (!busy && issue?.index !== undefined) {
      panel.current?.querySelector<HTMLInputElement>('[data-project="' + issue.index + '"] input, [data-deploy="' +
        issue.index + '"] input:not(:disabled)')?.focus();
    }
  }, [issue, busy]);

  const [drawer, setDrawer] = useState<{ id?: string; expectedRevision: number } | null>(null);
  const [tplName, setTplName] = useState("");
  const [tried, setTried] = useState(false);
  const [steps, setSteps] = useState<FlowNode[]>([]);

  const startRun = useAction(
    ({ template, revision, confirmEnvironment }: { template: string; revision: number; confirmEnvironment?: string }) =>
      startWorkflowRun(env, { template, revision, confirmEnvironment }),
    {
      invalidate: [releaseKeys.workflows(env)],
      success: W.started,
      onSuccess: (res) => navigate(envHref(env, `release/workflows/runs/${enc(res.id)}`)),
    },
  );

  // Deduplicate templates by id keeping highest revision
  const latestTemplates = useMemo(() => {
    const map = new Map<string, FlowTemplateRow>();
    for (const row of query.data?.templates ?? []) {
      const cur = map.get(row.id);
      if (!cur || row.revision > cur.revision) map.set(row.id, row);
    }
    return [...map.values()];
  }, [query.data]);

  const filteredTemplates = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return latestTemplates.filter((t) => !kw || t.name.toLowerCase().includes(kw));
  }, [latestTemplates, list.q]);

  const filteredRuns = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data?.runs ?? []).filter((r) => !kw || r.name.toLowerCase().includes(kw) || r.id.toLowerCase().includes(kw));
  }, [query.data, list.q]);

  const hasCycle = useMemo(() => hasWorkflowCycle(steps), [steps]);

  const openNew = () => {
    setTplName("");
    setSteps([{ key: "step-1", kind: "checkpoint", after: [] }]);
    setTried(false);
    setIssue(undefined);
    setDrawer({ expectedRevision: 0 });
  };

  const openNewRevision = (tpl: FlowTemplateRow) => {
    setTplName(tpl.name);
    setSteps((tpl.spec?.steps ?? []).map((st) => ({ ...st, after: [...(st.after ?? [])] })));
    setTried(false);
    setIssue(undefined);
    setDrawer({ id: tpl.id, expectedRevision: tpl.revision });
  };

  const submitTemplate = async () => {
    if (request.current || !drawer || !canWrite || !current(client, session)) return;
    setIssue(undefined);
    if (!tplName.trim()) {
      setTried(true);
      return;
    }
    if (steps.length === 0) {
      void message.error(W.needStep);
      return;
    }
    if (steps.some((st) => !isValidSlug(st.key))) {
      void message.error(msg.release.releases.invalidSlug);
      return;
    }
    if (!hasCycle && !graphOK(steps)) { setIssue({ text: D.graph }); return; }
    const deployments: { release: NonNullable<FlowNode["release"]> }[] = [];
    for (const [index, step] of steps.entries()) {
      if (step.kind !== "deploy") continue;
      const reason = session.deploy ? releaseIssue(step.release) : D.denied;
      if (reason || !step.release) { setIssue({ index, text: reason || D.missing }); return; }
      deployments.push({ release: step.release });
    }
    const missing = steps.findIndex(st => st.kind === "delivery_plan" && (!session.read || !st.deliveryProjectId));
    if (missing >= 0) {
      setIssue({ index: missing, text: session.read ? W.needDeliveryProject : M.denied });
      return;
    }
    if (hasCycle) {
      void message.error(W.cycleError);
      return;
    }
    const c = new AbortController();
    request.current = c;
    const valid = () => !c.signal.aborted && current(client, session);
    setBusy(true);
    let sent = false;
    try {
      const verified = new Set<string>();
      for (const [index, step] of steps.entries()) {
        if (step.kind !== "delivery_plan" || !step.deliveryProjectId || verified.has(step.deliveryProjectId)) continue;
        try {
          await resolveProject(env, step.deliveryProjectId, c.signal);
        } catch (e) {
          if (valid()) setIssue({ index, text: reason(e) });
          return;
        }
        if (!valid()) return;
        verified.add(step.deliveryProjectId);
      }
      if (!valid()) return;
      if (deployments.length) {
        const reason = await recheck(env, deployments, c.signal);
        if (!valid()) return;
        if (reason) { setIssue({ text: reason }); return; }
      }
      const name = tplName.trim();
      sent = true;
      const receipt = await saveWorkflowTemplate(env, {
        id: drawer.id, expectedRevision: drawer.expectedRevision, spec: { name, steps },
      }, c.signal);
      if (!valid()) return;
      if (!receipt?.id || (drawer.id && receipt.id !== drawer.id) || receipt.revision !== drawer.expectedRevision + 1)
        throw new Error(M.discard);
      await client.invalidateQueries({ queryKey: releaseKeys.workflows(env), refetchType: "none" });
      const refreshed = await query.refetch();
      if (!valid()) return;
      const rows = refreshed.data?.templates?.filter(row => row.id === receipt.id && row.revision === receipt.revision);
      if (refreshed.error || rows?.length !== 1 || rows[0].name !== name || !matches(rows[0], steps) || !sameSteps(steps, rows[0].spec.steps))
        throw new Error(M.discard);
      setDrawer(null);
      void message.success(W.saved);
    } catch (e) {
      if (!valid()) return;
      if (isApiError(e) && e.status === 422) {
        const match = e.fieldErrors.map(f => /^(?:spec\.)?steps\[(\d+)\]\.deliveryProjectId$/.exec(f.field))
          .find(m => m && steps[+m[1]]?.kind === "delivery_plan");
        setIssue(match ? { index: +match[1], text: M.error } : { text: deployments.length ? D.failed : M.invalid });
      } else if (deployments.length && isApiError(e) && e.status === 400) setIssue({ text: D.failed });
      else setIssue({ text: isApiError(e) && e.status === 409 ? M.conflict :
        isApiError(e) && [401, 403, 404].includes(e.status) ? M.unavailable : sent ? M.discard : M.failure });
    } finally {
      request.current = null;
      if (valid()) setBusy(false);
    }
  };

  const runCols: Column<FlowRunRow>[] = [
    {
      key: "name",
      title: W.runCols.template,
      render: (_, r) => <NameLink to={envHref(env, `release/workflows/runs/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    { key: "rev", title: W.runCols.revision, width: 92, render: (_, r) => <Mono>v{r.revision}</Mono> },
    {
      key: "st",
      title: W.runCols.state,
      width: 112,
      render: (_, r) => <StatusDot tone={flowStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    { key: "own", title: W.runCols.owner, width: 120, render: (_, r) => <Person name={r.owner} /> },
    { key: "at", title: W.runCols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "end", title: W.runCols.endedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.endedAt} /> },
    {
      key: "ops",
      title: W.runCols.actions,
      width: 100,
      render: (_, r) => (
        <RowActions actions={[{ key: "go", label: msg.release.releases.detail, onClick: () => navigate(envHref(env, `release/workflows/runs/${enc(r.id)}`)) }]} />
      ),
    },
  ];

  const tplCols: Column<FlowTemplateRow>[] = [
    { key: "name", title: W.tplCols.name, dataIndex: "name" },
    { key: "rev", title: W.tplCols.revision, width: 100, render: (_, r) => <Mono>v{r.revision}</Mono> },
    { key: "cnt", title: W.tplCols.steps, width: 88, align: "right", render: (_, r) => String(r.spec?.steps?.length ?? 0) },
    { key: "at", title: W.tplCols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: W.tplCols.actions,
      width: 190,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec
              ? {
                  key: "run",
                  label: W.startRun,
                  onClick: () =>
                    void confirm({
                      title: W.startTitle(r.name, r.revision),
                      content: prod.isProd ? W.prodStartBody : undefined,
                      okText: W.startConfirm,
                      ...prod.confirmProps,
                      onOk: () => startRun.mutateAsync({ template: r.id, revision: r.revision, confirmEnvironment: prod.confirmEnvironment }),
                    }),
                }
              : false,
            canWrite ? { key: "rev", label: W.editTemplate, onClick: () => openNewRevision(r) } : false,
          ]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <CardTabs
        label={W.tabs.runs}
        active={tab}
        items={[
          { key: "runs", label: W.tabs.runs, to: envHref(env, "release/workflows"), count: query.data?.runs?.length },
          { key: "templates", label: W.tabs.templates, to: envHref(env, "release/workflows/templates"), count: latestTemplates.length },
        ]}
      />
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: W.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite ? (
            <Button type="primary" icon={<Plus size={15} />} onClick={openNew}>
              {W.createTemplate}
            </Button>
          ) : undefined
        }
      />

      {tab === "runs" ? (
        <DataTable<FlowRunRow>
          columns={runCols}
          data={filteredRuns}
          rowKey={(r) => r.id}
          query={query}
          empty={{ title: W.emptyRuns, description: W.emptyRunsDesc }}
        />
      ) : (
        <DataTable<FlowTemplateRow>
          columns={tplCols}
          data={filteredTemplates}
          rowKey={(r) => `${r.id}:${r.revision}`}
          query={query}
          empty={{ title: W.emptyTemplates, description: W.emptyTemplatesDesc }}
        />
      )}

      <FormDrawer
        open={drawer !== null}
        title={drawer?.id ? W.editTemplate : W.createTemplate}
        size={720}
        submitting={busy}
        onClose={() => { if (!request.current) setDrawer(null); }}
        onSubmit={() => void submitTemplate()}
      >
        <div ref={panel} inert={busy}>
        <VStack gap={16} onChange={() => setIssue(undefined)}>
          {issue && issue.index === undefined && <Notice type="error">{issue.text}</Notice>}
          {hasCycle && <Notice type="error">{W.cycleError}</Notice>}
          <Field label={W.name} required error={tried && !tplName.trim() ? msg.common.fieldRequired(W.name) : undefined}>
            <Input aria-label={W.name} disabled={!!drawer?.id} value={tplName} status={tried && !tplName.trim() ? "error" : undefined} onChange={(e) => setTplName(e.target.value)} />
          </Field>
          <HStack justify="between">
            <Label required>{W.steps}</Label>
            <Button
              size="small"
              icon={<Plus size={14} />}
              onClick={() => setSteps((prev) => [...prev, { key: `step-${prev.length + 1}`, kind: "checkpoint", after: [] }])}
            >
              {W.addStep}
            </Button>
          </HStack>
          {steps.map((st, idx) => (
            <div key={idx} className={s.box}>
              <Grid cols={2}>
                <VStack gap={4}>
                  <Label required>{W.stepKey}</Label>
                  <Input
                    aria-label={W.stepKey}
                    value={st.key}
                    onChange={(e) => setSteps((prev) => prev.map((x, i) => (i === idx ? { ...x, key: e.target.value.trim() } : x)))}
                  />
                </VStack>
                <VStack gap={4}>
                  <Label required>{W.stepKind}</Label>
                  <HStack>
                    <Select
                      className={s.selectMed} aria-label={W.stepKind}
                      value={st.kind}
                      onChange={kind => {
                        setIssue(undefined);
                        setSteps(prev => prev.map((x, i) => i === idx ? { ...x, kind, release: kind === "deploy" ? blank() : undefined, deliveryProjectId: undefined } : x));
                      }}
                      options={["checkpoint", "delivery_plan", "deploy"].map(k => ({ value: k, label: W.stepKinds[k],
                        disabled: k === "delivery_plan" && !session.read || k === "deploy" && !session.deploy,
                        title: k === "delivery_plan" && !session.read ? M.denied : k === "deploy" && !session.deploy ? D.denied : undefined }))}
                    />
                    {steps.length > 1 && (
                      <Button size="small" type="text" danger icon={<Trash2 size={14} />} onClick={() => { setIssue(undefined); setSteps(prev => prev.filter((_, i) => i !== idx)); }} />
                    )}
                  </HStack>
                </VStack>
              </Grid>
              {drawer && st.kind === "deploy" && <div data-deploy={idx}>
                {issue?.index === idx && <Notice type="error">{issue.text}</Notice>}
                <DeployFields session={session} busy={busy} value={st.release ?? blank()} change={release => {
                  setIssue(undefined);
                  setSteps(prev => prev.map((x, i) => i === idx ? { ...x, release } : x));
                }} />
              </div>}
              {drawer && st.kind === "delivery_plan" && (
                <ProjectSelect session={session} id={st.deliveryProjectId} index={idx}
                  error={issue?.index === idx ? issue.text : undefined}
                  change={id => {
                    setIssue(undefined);
                    setSteps(prev => prev.map((x, i) => i === idx ? { ...x, deliveryProjectId: id } : x));
                  }} />
              )}
              <VStack gap={4}>
                <Label optional>{W.stepAfter}</Label>
                <Select
                  mode="multiple"
                  aria-label={W.stepAfter}
                  value={st.after ?? []}
                  onChange={(after) => setSteps((prev) => prev.map((x, i) => (i === idx ? { ...x, after } : x)))}
                  options={steps.filter((_, i) => i !== idx).map((x) => ({ value: x.key, label: x.key }))}
                />
              </VStack>
              {st.after.length > 0 && (
                <HStack gap={4}>
                  {st.after.map((d) => (
                    <Tag key={d}>{d}</Tag>
                  ))}
                </HStack>
              )}
            </div>
          ))}
        </VStack>
        </div>
      </FormDrawer>
    </Card>
  );
}
