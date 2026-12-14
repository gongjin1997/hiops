// 服务检查（DESIGN.md 7.16，P1）：周期性 HTTP/TCP/进程/脚本检查列表、720 抽屉结构化表单（R1 无 JSON）、试运行与运行记录。
import { useMemo, useState } from "react";
import { App, Button, Form, Input, InputNumber, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { Grid } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import type { Tone } from "@/lib/status";
import { monitorApi, monitorKeys, useCheckRuns, useChecks, type CheckDefinition, type CheckInput, type CheckRun } from "../api";
import { useCheckNotifications } from "../CheckNotifications";
import s from "../monitor.module.css";

const M = msg.monitor;
const C = M.checks;

const verdictTone = (v?: string): Tone =>
  v === "pass" || v === "passed" || v === "succeeded" ? "success" : v === "fail" || v === "failed" || v === "error" ? "error" : "neutral";

function targetSummary(d: CheckDefinition): string {
  const c = d.config ?? {};
  if (d.checkType === "http") return `${c.method || "GET"} ${c.url || ""}`.trim();
  if (d.checkType === "tcp") return `${c.host || ""}:${c.port ?? ""}`;
  if (d.checkType === "process") return c.processName || c.processPattern || "";
  if (d.checkType === "script") return c.scriptName || "";
  return "";
}

export function ChecksPage() {
  const env = useRequiredEnvId();
  return <EnvironmentChecks key={env} env={env} />;
}

function EnvironmentChecks({ env }: { env: string }) {
  const perms = usePermissions(env);
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const confirm = useConfirm();
  const { message } = App.useApp();
  const list = useListState({ filterKeys: ["checkType", "executor"] });
  const checks = useChecks(env);
  const [drawer, setDrawer] = useState<{ item?: CheckDefinition } | null>(null);
  const [runsFor, setRunsFor] = useState<CheckDefinition | null>(null);
  const canWrite = perms.has("observe.check:write");

  const notifications = useCheckNotifications(env, !perms.error && perms.has("observe.metric:read"), checks.data?.items, () => canWrite);

  const rows = useMemo(() => {
    const q = list.q.toLowerCase();
    const ct = list.filters.checkType;
    const ex = list.filters.executor;
    return (checks.data?.items ?? []).filter((d) => {
      if (ct && d.checkType !== ct) return false;
      if (ex && d.executor !== ex) return false;
      if (!q) return true;
      return d.name.toLowerCase().includes(q) || targetSummary(d).toLowerCase().includes(q);
    });
  }, [checks.data, list.q, list.filters.checkType, list.filters.executor]);

  const remove = useAction((id: string) => monitorApi.deleteCheck(env, id), {
    success: C.deleted,
    invalidate: [monitorKeys.checks(env)],
    errorToast: false,
  });
  const runNow = useAction((id: string) => monitorApi.runCheck(env, id), {
    invalidate: [monitorKeys.checks(env)],
    onSuccess: (r) => void message.success(C.runTriggered(r.summary)),
  });

  const columns: Column<CheckDefinition>[] = [
    { key: "name", title: C.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "type", title: C.cols.type, width: 92, render: (_, r) => <Tag outline>{C.types[r.checkType] ?? r.checkType}</Tag> },
    { key: "executor", title: C.cols.executor, width: 96, render: (_, r) => C.executors[r.executor] ?? r.executor },
    { key: "target", title: C.cols.target, render: (_, r) => <Mono>{targetSummary(r) || msg.common.empty}</Mono> },
    { key: "period", title: C.cols.period, width: 104, render: (_, r) => C.periodSec(r.periodSeconds) },
    {
      key: "verdict",
      title: C.cols.verdict,
      width: 100,
      render: (_, r) => <StatusDot tone={verdictTone(r.lastVerdict)}>{C.verdicts[r.lastVerdict ?? "pending"] ?? r.lastVerdict ?? msg.common.empty}</StatusDot>,
    },
    { key: "failures", title: C.cols.failures, width: 120, render: (_, r) => <Mono>{C.failurePair(r.consecutiveFailures, r.alertAfterFailures)}</Mono> },
    { key: "lastRun", title: C.cols.lastRun, width: TIME_WIDTH, keepWidth: true, priority: 1, render: (_, r) => <Time value={r.lastRunAt} /> },
    {
      key: "ops",
      title: C.cols.actions,
      width: canWrite ? 210 : notifications.available ? 148 : 100,
      render: (_, r) => (
        <RowActions
          actions={[
            ...(canWrite ? [{ key: "run", label: C.runNow, onClick: () => runNow.mutate(r.id) }] : []),
            { key: "runs", label: C.runsHistory, onClick: () => setRunsFor(r) },
            notifications.action(r.id),
            ...(canWrite ? [
              { key: "edit", label: M.common.edit, onClick: () => setDrawer({ item: r }) },
              {
                key: "delete",
                label: M.common.delete,
                danger: true,
                onClick: () => void confirm({
                  title: C.deleteTitle(r.name),
                  content: C.deleteBody,
                  okText: M.common.delete,
                  danger: true,
                  typeToConfirm: isProd ? r.name : undefined,
                  onOk: () => remove.mutateAsync(r.id),
                }),
              },
            ] : []),
          ]}
        />
      ),
    },
  ];

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: C.search }}
        filters={[
          { key: "checkType", label: C.type, value: list.filters.checkType, onChange: (v) => list.setFilter("checkType", v), options: Object.entries(C.types).map(([value, label]) => ({ value, label })) },
          { key: "executor", label: C.executor, value: list.filters.executor, onChange: (v) => list.setFilter("executor", v), options: Object.entries(C.executors).map(([value, label]) => ({ value, label })) },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={checks.dataUpdatedAt}
        onRefresh={() => { void checks.refetch(); notifications.refresh(); }}
        refreshing={checks.isFetching}
        actions={canWrite && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({})}>{C.create}</Button>}
      />
      {notifications.feedback}
      {notifications.dialog}
      <DataTable<CheckDefinition>
        columns={columns}
        rowKey={(r) => r.id}
        data={checks.data ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize) : undefined}
        query={checks}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
        empty={{ title: C.emptyTitle, description: C.emptyDesc, action: canWrite ? <Button type="primary" onClick={() => setDrawer({})}>{C.create}</Button> : undefined }}
        noMatch={list.filtered && { title: C.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav["monitor.checks"]}
      />
      {canWrite && drawer && <CheckDrawer env={env} item={drawer.item} onClose={() => setDrawer(null)} />}
      {runsFor && <CheckRunsDrawer env={env} check={runsFor} onClose={() => setRunsFor(null)} />}
    </PageCard>
  );
}

interface CheckFormValues {
  name: string;
  checkType: "http" | "tcp" | "process" | "script";
  executor: "platform" | "node";
  status: string;
  url?: string;
  method?: string;
  expectStatusMin?: number;
  expectStatusMax?: number;
  expectBodyContains?: string;
  host?: string;
  port?: number;
  processName?: string;
  processPattern?: string;
  minInstances?: number;
  scriptName?: string;
  executeUser?: string;
  periodSeconds: number;
  attempts: number;
  intervalSeconds: number;
  timeoutSeconds: number;
  alertAfterFailures: number;
  passThresholdPercent: number;
}

function CheckDrawer({ env, item, onClose }: { env: string; item?: CheckDefinition; onClose: () => void }) {
  const [form] = Form.useForm<CheckFormValues>();
  const [dirty, setDirty] = useState(false);
  const checkType = Form.useWatch("checkType", form) ?? item?.checkType ?? "http";
  const editing = !!item;

  const save = useAction(
    (v: CheckFormValues) => {
      const config =
        v.checkType === "http"
          ? {
            method: v.method || "GET",
            url: (v.url ?? "").trim(),
            expectStatusMin: v.expectStatusMin ?? 200,
            expectStatusMax: v.expectStatusMax ?? 399,
            expectBodyContains: (v.expectBodyContains ?? "").trim() || undefined,
          }
          : v.checkType === "tcp"
            ? { host: (v.host ?? "").trim(), port: v.port ?? 80 }
            : v.checkType === "process"
              ? { processName: (v.processName ?? "").trim(), processPattern: (v.processPattern ?? "").trim() || undefined, minInstances: v.minInstances ?? 1 }
              : { scriptName: (v.scriptName ?? "").trim(), executeUser: (v.executeUser ?? "").trim() || undefined };
      const executor = v.checkType === "process" || v.checkType === "script" ? "node" : v.executor;
      const body: CheckInput = {
        // 编辑会整条覆盖检查定义，保留表单里不可改的归属和阶段。
        scopeType: item?.scopeType ?? "periodic",
        scopeId: item?.scopeId,
        stage: item?.stage,
        name: v.name.trim(),
        checkType: v.checkType,
        executor,
        status: v.status || "active",
        config,
        startupDelaySeconds: item?.startupDelaySeconds ?? 0,
        attempts: v.attempts ?? 1,
        intervalSeconds: v.intervalSeconds ?? 5,
        timeoutSeconds: v.timeoutSeconds ?? 10,
        passThresholdPercent: v.passThresholdPercent ?? 100,
        periodSeconds: v.periodSeconds ?? 60,
        alertAfterFailures: v.alertAfterFailures ?? 3,
      };
      return item ? monitorApi.updateCheck(env, item.id, body) : monitorApi.createCheck(env, body);
    },
    { success: editing ? C.saved : C.created, invalidate: [monitorKeys.checks(env)], errorToast: false, onSuccess: onClose },
  );

  return (
    <FormDrawer
      open
      size={720}
      title={item ? C.edit(item.name) : C.create}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={save.isPending}
      submitText={editing ? M.common.save : M.common.create}
      error={save.error ? errorText(save.error) : undefined}
      dirty={dirty}
    >
      <Form
        form={form}
        layout="vertical"
        initialValues={{
          name: item?.name ?? "",
          checkType: (item?.checkType as CheckFormValues["checkType"]) ?? "http",
          executor: (item?.executor as CheckFormValues["executor"]) ?? "platform",
          status: item?.status ?? "active",
          url: item?.config?.url ?? "",
          method: item?.config?.method ?? "GET",
          expectStatusMin: item?.config?.expectStatusMin ?? 200,
          expectStatusMax: item?.config?.expectStatusMax ?? 399,
          expectBodyContains: item?.config?.expectBodyContains ?? "",
          host: item?.config?.host ?? "",
          port: item?.config?.port ?? 80,
          processName: item?.config?.processName ?? "",
          processPattern: item?.config?.processPattern ?? "",
          minInstances: item?.config?.minInstances ?? 1,
          scriptName: item?.config?.scriptName ?? "",
          executeUser: item?.config?.executeUser ?? "",
          periodSeconds: item?.periodSeconds ?? 60,
          attempts: item?.attempts ?? 1,
          intervalSeconds: item?.intervalSeconds ?? 5,
          timeoutSeconds: item?.timeoutSeconds ?? 10,
          alertAfterFailures: item?.alertAfterFailures ?? 3,
          passThresholdPercent: item?.passThresholdPercent ?? 100,
        }}
        onFinish={(v) => save.mutate(v)}
        onValuesChange={() => setDirty(true)}
      >
        <Grid cols={2}>
          <Form.Item name="name" label={C.form.name} rules={[{ required: true, whitespace: true, message: C.form.nameRequired }]}>
            <Input maxLength={128} autoFocus={!editing} />
          </Form.Item>
          <Form.Item name="status" label={C.form.status}>
            <Select options={["active", "disabled"].map((k) => ({ value: k, label: C.statuses[k] }))} />
          </Form.Item>
          <Form.Item name="checkType" label={C.form.checkType} rules={[{ required: true }]}>
            <Select options={Object.entries(C.types).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          <Form.Item name="executor" label={C.form.executor}>
            <Select
              disabled={checkType === "process" || checkType === "script"}
              options={Object.entries(C.executors).map(([value, label]) => ({ value, label }))}
            />
          </Form.Item>
        </Grid>

        {checkType === "http" && (
          <>
            <Grid cols={2}>
              <Form.Item name="method" label={C.form.method}>
                <Select options={["GET", "HEAD", "POST"].map((m) => ({ value: m, label: m }))} />
              </Form.Item>
              <Form.Item name="url" label={C.form.url} rules={[{ required: true, whitespace: true, message: C.form.urlRequired }]}>
                <Input placeholder={C.form.urlPlaceholder} maxLength={512} spellCheck={false} />
              </Form.Item>
              <Form.Item name="expectStatusMin" label={C.form.expectMin}>
                <InputNumber min={100} max={599} style={{ width: "100%" }} />
              </Form.Item>
              <Form.Item name="expectStatusMax" label={C.form.expectMax}>
                <InputNumber min={100} max={599} style={{ width: "100%" }} />
              </Form.Item>
            </Grid>
            <Form.Item name="expectBodyContains" label={C.form.expectBody}>
              <Input maxLength={256} spellCheck={false} />
            </Form.Item>
          </>
        )}

        {checkType === "tcp" && (
          <Grid cols={2}>
            <Form.Item name="host" label={C.form.host} rules={[{ required: true, whitespace: true, message: C.form.hostRequired }]}>
              <Input placeholder={C.form.hostPlaceholder} maxLength={256} spellCheck={false} />
            </Form.Item>
            <Form.Item name="port" label={C.form.port} rules={[{ required: true }]}>
              <InputNumber min={1} max={65535} style={{ width: "100%" }} />
            </Form.Item>
          </Grid>
        )}

        {checkType === "process" && (
          <Grid cols={3}>
            <Form.Item name="processName" label={C.form.processName} rules={[{ required: true, whitespace: true }]}>
              <Input maxLength={128} spellCheck={false} />
            </Form.Item>
            <Form.Item name="processPattern" label={C.form.processPattern}>
              <Input maxLength={256} spellCheck={false} />
            </Form.Item>
            <Form.Item name="minInstances" label={C.form.minInstances}>
              <InputNumber min={1} max={1000} style={{ width: "100%" }} />
            </Form.Item>
          </Grid>
        )}

        {checkType === "script" && (
          <Grid cols={2}>
            <Form.Item name="scriptName" label={C.form.scriptName} rules={[{ required: true, whitespace: true }]}>
              <Input maxLength={128} spellCheck={false} />
            </Form.Item>
            <Form.Item name="executeUser" label={C.form.executeUser}>
              <Input maxLength={64} spellCheck={false} />
            </Form.Item>
          </Grid>
        )}

        <Grid cols={3}>
          <Form.Item name="periodSeconds" label={C.form.periodSeconds}>
            <InputNumber min={0} max={86400} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="timeoutSeconds" label={C.form.timeoutSeconds}>
            <InputNumber min={1} max={300} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="alertAfterFailures" label={C.form.alertAfterFailures}>
            <InputNumber min={1} max={20} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="attempts" label={C.form.attempts}>
            <InputNumber min={1} max={10} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="intervalSeconds" label={C.form.intervalSeconds}>
            <InputNumber min={1} max={120} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="passThresholdPercent" label={C.form.passThreshold}>
            <InputNumber min={1} max={100} style={{ width: "100%" }} />
          </Form.Item>
        </Grid>
      </Form>
    </FormDrawer>
  );
}

function CheckRunsDrawer({ env, check, onClose }: { env: string; check: CheckDefinition; onClose: () => void }) {
  const runs = useCheckRuns(env, check.id);
  const cols: Column<CheckRun>[] = [
    { key: "startedAt", title: C.runCols.startedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.startedAt} /> },
    { key: "trigger", title: C.runCols.trigger, width: 96, render: (_, r) => C.triggers[r.triggerType] ?? r.triggerType },
    { key: "status", title: C.runCols.status, width: 96, render: (_, r) => <StatusDot tone={verdictTone(r.status)}>{C.verdicts[r.status] ?? r.status}</StatusDot> },
    { key: "passRate", title: C.runCols.passRate, width: 96, render: (_, r) => `${r.passRate}%` },
    { key: "summary", title: C.runCols.summary, render: (_, r) => r.summary || msg.common.empty },
  ];
  return (
    <FormDrawer open size={720} title={C.runsDrawerTitle(check.name)} onClose={onClose} onSubmit={onClose} readOnly>
      <DataTable<CheckRun>
        inset
        noFoot
        columns={cols}
        rowKey={(r) => r.id}
        data={runs.data?.items}
        query={runs}
        empty={{ title: C.noRuns }}
        ariaLabel={C.runsHistory}
      />
    </FormDrawer>
  );
}
