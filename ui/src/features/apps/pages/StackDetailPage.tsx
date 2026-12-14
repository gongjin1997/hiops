// 部署堆栈详情（DESIGN.md 7.5，P7）：左栏对象面板与步骤列表，右栏执行目标与日志、堆栈运维（状态检查与运维命令）、执行参数。
import { useMemo, useState } from "react";
import { useParams } from "react-router";
import { App as AntdApp, Button, Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { Descriptions, ObjectPanel } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { LogViewer } from "@/components/Log/LogViewer";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { usePermissions } from "@/lib/auth";
import { productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { Bindings } from "../versions/Bindings";
import L from "../versions/messages.json";
import {
  appsKeys,
  executeStackAction,
  runStackOpsCommand,
  triggerStackOpsStatusCheck,
  useStack,
  useStackLogs,
  useStackOps,
  type ExecTarget,
} from "../api";
import { eventsToLogLines, runStatusTone } from "../util";
import { GroupDiagram } from "../sections/GroupDiagram";
import { executionGraph } from "../groupGraph";
import s from "../apps.module.css";

const S = msg.apps.stacks;
const D = S.detailPage;
const ST = msg.apps.status;

export function StackDetailPage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const { id } = useParams<{ id: string }>();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const canExec = perms.has("deploy.stack:execute");
  const canOps = perms.has("deploy.stackops:execute") || canExec;

  const [tab, setTab] = useState("execution");
  const [selectedStepId, setSelectedStepId] = useState("");

  const stackQuery = useStack(env, id);
  const stack = stackQuery.data;
  const running = stack?.status === "running" || stack?.status === "pending";
  const logsQuery = useStackLogs(env, id, running);
  const opsQuery = useStackOps(env, id, tab === "ops" && !stack?.runGroupId);

  const act = useAction(
    (payload: "cancel" | "retry" | "resume" | { action: "cancel" | "retry" | "resume"; confirmEnvironment?: string }) =>
      typeof payload === "string"
        ? executeStackAction(env, id ?? "", payload)
        : executeStackAction(env, id ?? "", payload.action, { confirmEnvironment: payload.confirmEnvironment }),
    {
      invalidate: [appsKeys.stack(env, id ?? ""), appsKeys.stackLogs(env, id ?? ""), appsKeys.stacks(env)],
    },
  );

  const triggerCheck = useAction(() => triggerStackOpsStatusCheck(env, id ?? ""), {
    invalidate: [appsKeys.stackOps(env, id ?? "")],
    success: D.opsChecked,
  });

  const runCmd = useAction(
    ({ commandName, confirmEnvironment }: { commandName: string; confirmEnvironment?: string }) =>
      runStackOpsCommand(env, id ?? "", commandName, { confirmEnvironment }),
    {
      onSuccess: (_, vars) => void message.success(D.opsCmdSubmitted(vars.commandName)),
    },
  );

  const steps = useMemo(() => stack?.run?.steps ?? [], [stack?.run?.steps]);
  const runDiagram = useMemo(() => stack?.runGroupId ? executionGraph(steps, stack.members) : [], [stack?.runGroupId, stack?.members, steps]);
  const activeStep = steps.find((st) => st.id === selectedStepId) ?? steps[0];
  const logLines = useMemo(() => eventsToLogLines(logsQuery.data?.events ?? []), [logsQuery.data]);
  const paramEntries = useMemo(() => Object.entries(stack?.parameters ?? {}).map(([key, value]) => ({ key, value })), [stack?.parameters]);

  if (stackQuery.isLoading) {
    return (
      <SplitCard>
        <Pane width="side"><div className={s.pad}><Skeleton active /></div></Pane>
        <Pane><div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div></Pane>
      </SplitCard>
    );
  }
  if (stackQuery.error || !stack) {
    return <ErrorState error={stackQuery.error} onRetry={() => void stackQuery.refetch()} />;
  }

  const targetCols: Column<ExecTarget>[] = [
    { key: "tgt", title: D.targetCols.target, render: (_, r) => <Mono>{r.targetKey}</Mono> },
    { key: "kind", title: D.targetCols.kind, width: 100, render: (_, r) => <Tag>{r.targetKind}</Tag> },
    {
      key: "st",
      title: D.targetCols.status,
      width: 132,
      render: (_, r) => <StatusDot tone={runStatusTone(r.status)}>{ST[r.status] ?? r.status}</StatusDot>,
    },
    { key: "att", title: D.targetCols.attempts, width: 96, align: "right", render: (_, r) => `${r.attemptCount}/${r.maxAttempts}` },
    { key: "msg", title: D.targetCols.message, dataIndex: "errorMessage", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
  ];

  const handleRunCommand = (commandName: string) => {
    void confirm({
      title: D.opsCmdConfirm(commandName),
      okText: D.opsRunCmd(commandName),
      ...prod.confirmProps,
      onOk: () => runCmd.mutateAsync({ commandName, confirmEnvironment: prod.confirmEnvironment }),
    });
  };

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={stack.name}
          meta={<StatusDot tone={runStatusTone(stack.status)}>{ST[stack.status] ?? stack.status}</StatusDot>}
          facts={[
            ...(!stack.runGroupId ? [{ label: L.version, value: <Bindings env={env} stack={stack} /> }] : []),
            { label: D.facts.service, value: stack.serviceName || msg.common.empty },
            { label: D.facts.creator, value: <Person name={stack.createdBy} /> },
            { label: D.facts.createdAt, value: <Time value={stack.createdAt} /> },
            { label: D.facts.runId, value: <CopyText value={stack.executionRunId} /> },
          ]}
        />
        <div className={s.sidePad}>
          <span className={s.muted}>{D.stepsTitle}</span>
          <div className={s.scroll}>
            {steps.map((st) => (
              <button
                key={st.id}
                type="button"
                className={[s.stepBtn, activeStep?.id === st.id ? s.stepBtnActive : ""].join(" ")}
                onClick={() => setSelectedStepId(st.id)}
              >
                <span>{st.name}</span>
                <StatusDot tone={runStatusTone(st.status)} small>{ST[st.status] ?? st.status}</StatusDot>
              </button>
            ))}
          </div>
        </div>
      </Pane>

      <Pane>
        <CardHead
          title={activeStep?.name ?? stack.name}
          sub={activeStep?.executorType}
          line
          extra={
            <HStack>
              {canExec && (stack.status === "failed" || stack.status === "cancelled") && (
                <Button
                  type="primary"
                  loading={act.isPending}
                  onClick={() => {
                    if (prod.isProd) {
                      void confirm({
                        title: S.prodRetryTitle(stack.name),
                        content: S.prodRetryBody,
                        okText: S.retry,
                        ...prod.confirmProps,
                        onOk: () => act.mutateAsync({ action: "retry", confirmEnvironment: prod.confirmEnvironment }),
                      });
                      return;
                    }
                    void act.mutateAsync("retry");
                  }}
                >
                  {S.retry}
                </Button>
              )}
              {canExec && running && (
                <Button
                  danger
                  loading={act.isPending}
                  onClick={() =>
                    void confirm({
                      title: S.cancelTitle(stack.name),
                      content: S.cancelBody,
                      okText: S.cancel,
                      danger: true,
                      onOk: () => act.mutateAsync("cancel"),
                    })
                  }
                >
                  {S.cancel}
                </Button>
              )}
            </HStack>
          }
        />

        <LocalTabs
          label={D.tabs.execution}
          active={tab}
          onChange={setTab}
          items={[
            { key: "execution", label: D.tabs.execution },
            ...(!stack.runGroupId ? [{ key: "ops", label: D.tabs.ops }] : []),
            { key: "params", label: D.tabs.params, count: paramEntries.length },
          ]}
        />

        <CardBody scroll>
          {tab === "execution" && (
            <VStack gap={16}>
              {stack.runGroupId && <><SectionTitle>{L.members}</SectionTitle><Bindings env={env} stack={stack} /></>}
              {stack.run?.errorMessage && <Notice type="error">{stack.run.errorMessage}</Notice>}
              {!!runDiagram.length && <GroupDiagram columns={runDiagram} live selected={activeStep?.id}
                onSelect={(_, stepId) => setSelectedStepId(stepId)} />}
              {activeStep && (
                <>
                  <SectionTitle>{D.targetsTitle}</SectionTitle>
                  <DataTable<ExecTarget>
                    columns={targetCols}
                    data={activeStep.targets ?? []}
                    rowKey={(r) => r.id}
                    query={LOADED}
                    empty={{ title: msg.common.empty }}
                  />
                </>
              )}
              <SectionTitle>{D.logsTitle}</SectionTitle>
              {logLines.length === 0 ? (
                <EmptyState title={D.noLogs} />
              ) : (
                <LogViewer
                  lines={logLines}
                  running={running}
                  bordered
                  filename={`stack-${stack.id}.log`}
                  ariaLabel={D.logsTitle}
                />
              )}
            </VStack>
          )}

          {tab === "ops" && (
            <VStack gap={16}>
              {opsQuery.isLoading ? (
                <Skeleton active />
              ) : opsQuery.error ? <ErrorState error={opsQuery.error} onRetry={() => void opsQuery.refetch()} />
                : !opsQuery.data || ((opsQuery.data.commands?.length ?? 0) === 0 && (opsQuery.data.statusChecks?.length ?? 0) === 0) ? (
                <EmptyState title={D.opsNoConfig} action={<Bindings env={env} stack={stack} />} />
              ) : (
                <>
                  {opsQuery.data.hasNewerOpsConfig && <Notice type="info">{D.opsNewerHint}</Notice>}
                  <SectionTitle
                    extra={
                      canOps ? (
                        <Button size="small" type="primary" loading={triggerCheck.isPending} onClick={() => void triggerCheck.mutateAsync()}>
                          {D.opsCheckNow}
                        </Button>
                      ) : undefined
                    }
                  >
                    {D.opsStatusTitle}
                  </SectionTitle>
                  <Descriptions
                    items={[
                      { label: D.targetCols.target, value: opsQuery.data.hostName || opsQuery.data.hostIp || msg.common.empty },
                      { label: D.facts.status, value: opsQuery.data.serviceStatus || opsQuery.data.runningStatus || msg.common.empty },
                      { label: D.facts.createdAt, value: <Time value={opsQuery.data.lastStatusCheckAt} /> },
                    ]}
                  />

                  {(opsQuery.data.commands ?? []).length > 0 && (
                    <>
                      <SectionTitle>{D.opsCommandsTitle}</SectionTitle>
                      <HStack>
                        {opsQuery.data.commands.map((cmd) => {
                          const approved = cmd.scriptStatus === "approved";
                          return (
                            <Button
                              key={cmd.commandName}
                              disabled={!canOps || !approved}
                              title={approved ? undefined : D.opsNoScriptApproved}
                              loading={runCmd.isPending}
                              onClick={() => handleRunCommand(cmd.commandName)}
                            >
                              {D.opsRunCmd(cmd.commandName)}
                            </Button>
                          );
                        })}
                      </HStack>
                    </>
                  )}
                </>
              )}
            </VStack>
          )}

          {tab === "params" && (
            <DataTable
              columns={[
                { key: "k", title: D.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
                { key: "v", title: D.paramCols.value, render: (_, r) => <Mono>{r.value}</Mono> },
              ]}
              data={paramEntries}
              rowKey={(r) => r.key}
              query={LOADED}
              empty={{ title: D.noParams }}
            />
          )}
        </CardBody>
      </Pane>
    </SplitCard>
  );
}
