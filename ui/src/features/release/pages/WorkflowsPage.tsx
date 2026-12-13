// 编排流程（DESIGN.md 7.14，P6-07）：运行记录与编排模板双页签、有向无环图依赖编辑器（带客户端环检测 ISS-03）、一键启动编排。
import { useMemo, useState } from "react";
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
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  releaseKeys,
  saveWorkflowTemplate,
  startWorkflowRun,
  useDeliveryProjectOptions,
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
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();
  const list = useListState();

  const canWrite = perms.has("flow.workflow:write");
  const canExec = perms.has("flow.workflow:execute");

  const query = useWorkflows(env);
  const deliveryProjects = useDeliveryProjectOptions(env);

  const [drawer, setDrawer] = useState<{ id?: string; expectedRevision: number } | null>(null);
  const [tplName, setTplName] = useState("");
  const [tried, setTried] = useState(false);
  const [steps, setSteps] = useState<FlowNode[]>([]);

  const saveTpl = useAction(
    () => saveWorkflowTemplate(env, { id: drawer?.id, expectedRevision: drawer?.expectedRevision ?? 0, spec: { name: tplName.trim(), steps } }),
    {
      invalidate: [releaseKeys.workflows(env)],
      success: W.saved,
      onSuccess: () => setDrawer(null),
    },
  );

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
    setDrawer({ expectedRevision: 0 });
  };

  const openNewRevision = (tpl: FlowTemplateRow) => {
    setTplName(tpl.name);
    setSteps((tpl.spec?.steps ?? []).map((st) => ({ ...st, after: [...(st.after ?? [])] })));
    setTried(false);
    setDrawer({ id: tpl.id, expectedRevision: tpl.revision });
  };

  const submitTemplate = async () => {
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
    if (steps.some((st) => st.kind === "delivery_plan" && !st.deliveryProjectId)) {
      void message.error(W.needDeliveryProject);
      return;
    }
    if (hasCycle) {
      void message.error(W.cycleError);
      return;
    }
    await saveTpl.mutateAsync();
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
        submitting={saveTpl.isPending}
        onClose={() => setDrawer(null)}
        onSubmit={() => void submitTemplate()}
      >
        <VStack gap={16}>
          {hasCycle && <Notice type="error">{W.cycleError}</Notice>}
          <Field label={W.name} required error={tried && !tplName.trim() ? msg.common.fieldRequired(W.name) : undefined}>
            <Input disabled={!!drawer?.id} value={tplName} status={tried && !tplName.trim() ? "error" : undefined} onChange={(e) => setTplName(e.target.value)} />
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
                    value={st.key}
                    onChange={(e) => setSteps((prev) => prev.map((x, i) => (i === idx ? { ...x, key: e.target.value.trim() } : x)))}
                  />
                </VStack>
                <VStack gap={4}>
                  <Label required>{W.stepKind}</Label>
                  <HStack>
                    <Select
                      className={s.selectMed}
                      value={st.kind}
                      onChange={(kind) => setSteps((prev) => prev.map((x, i) => (i === idx ? { ...x, kind, deliveryProjectId: undefined } : x)))}
                      options={["checkpoint", "delivery_plan"].map((k) => ({ value: k, label: W.stepKinds[k] }))}
                    />
                    {steps.length > 1 && (
                      <Button size="small" type="text" danger icon={<Trash2 size={14} />} onClick={() => setSteps((prev) => prev.filter((_, i) => i !== idx))} />
                    )}
                  </HStack>
                </VStack>
              </Grid>
              {st.kind === "delivery_plan" && (
                <VStack gap={4}>
                  <Label required>{W.deliveryProject}</Label>
                  <Select
                    showSearch
                    optionFilterProp="label"
                    value={st.deliveryProjectId || undefined}
                    onChange={(pid) => setSteps((prev) => prev.map((x, i) => (i === idx ? { ...x, deliveryProjectId: pid } : x)))}
                    options={(deliveryProjects.data ?? []).map((p) => ({ value: p.id, label: `${p.name} (${p.product})` }))}
                  />
                </VStack>
              )}
              <VStack gap={4}>
                <Label optional>{W.stepAfter}</Label>
                <Select
                  mode="multiple"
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
      </FormDrawer>
    </Card>
  );
}
