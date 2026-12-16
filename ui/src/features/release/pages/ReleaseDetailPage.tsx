// 发布详情（DESIGN.md 7.12，P7）：展示目标节点进度与不确定回执提示、实时事件日志，支持终止、重试与回滚。
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button, Select, Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { CopyText, Mono, Time } from "@/components/Display/Display";
import { ObjectPanel } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { LogViewer } from "@/components/Log/LogViewer";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { SegmentBar } from "@/components/Progress/Progress";
import { EmptyState, ErrorState, ForbiddenState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { releaseAction, releaseKeys } from "../api";
import { releaseEventsToLogLines, releaseStatusTone } from "../util";
import { useAccess, type Access } from "../catalog/access";
import { useDetail } from "../records/read";
import { merge, useProgress } from "../records/events";
import L from "../catalog/messages.json";
import { NodeProgress, TaskCard } from "../nodeSelection/Progress";
import { eventsFor, nodeName } from "../nodeSelection/tasks";
import styles from "../nodeSelection/nodes.module.css";
import s from "../release.module.css";

const R = msg.release.releases;
const D = R.detailPage;
const ST = msg.release.status;

export function ReleaseDetailPage() {
  const env = useRequiredEnvId();
  const { id } = useParams<{ id: string }>();
  const identity = useAccess(env);
  if (!identity || !id) return <ForbiddenState />;
  return <ConfirmProvider key={identity.key + id}><Detail access={identity} id={id} /></ConfirmProvider>;
}

function Detail({ access, id }: { access: Access; id: string }) {
  const env = access.env;
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();

  const canExec = perms.has("release.release:execute");
  const canRollback = perms.has("release.release:rollback") || canExec;

  const query = useDetail(access, id);
  const stream = useProgress(access, id, query.isSuccess);
  const [node, setNode] = useState("");
  const rel = query.data;

  const alive = useRef(true);
  useLayoutEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const act = useAction(
    (payload: "cancel" | "retry" | "rollback" | { action: "cancel" | "retry" | "rollback"; confirmEnvironment?: string }) =>
      !alive.current || !access.current() ? Promise.reject(new Error(L.denied)) : typeof payload === "string"
        ? releaseAction(env, id ?? "", payload)
        : releaseAction(env, id ?? "", payload.action, { confirmEnvironment: payload.confirmEnvironment }),
    {
      invalidate: [releaseKeys.release(env, id ?? ""), releaseKeys.releases(env)],
      onSuccess: (res, vars) => {
        const action = typeof vars === "string" ? vars : vars.action;
        if (alive.current && access.current() && action !== "cancel" && res?.id && res.id !== id) navigate(envHref(env, `release/releases/${enc(res.id)}`));
      },
    },
  );

  const nodes = useMemo(() => [...(rel?.nodes ?? [])].sort((a, b) =>
    a.nodeName.localeCompare(b.nodeName) || a.nodeId.localeCompare(b.nodeId)), [rel?.nodes]);
  const active = nodes.find(row => row.id === node);
  const logLines = useMemo(() => {
    const events = merge(rel?.events ?? [], stream.items);
    return releaseEventsToLogLines(active ? eventsFor(events, active) : node ? [] : events);
  }, [rel?.events, stream.items, node, active]);

  if (query.isLoading) {
    return (
      <SplitCard>
        <Pane width="side"><div className={s.pad}><Skeleton active /></div></Pane>
        <Pane><div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div></Pane>
      </SplitCard>
    );
  }
  if (query.error || !rel) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }

  if (stream.status === L.denied || stream.status === L.streamError) {
    return <ErrorState title={stream.status} error={new Error(stream.status)} onRetry={() => {
      void query.refetch().then(result => { if (result.isSuccess) stream.retry(); });
    }} />;
  }

  const running = rel.status === "queued" || rel.status === "running";
  const okCount = nodes.filter((n) => n.status === "succeeded").length;
  const runCount = nodes.filter((n) => n.status === "running").length;
  const failCount = nodes.filter((n) => n.status === "failed").length;
  const waitCount = nodes.filter(n => n.status === "queued").length;
  const cancelled = nodes.filter(n => n.status === "cancelled").length;


  return (
    <SplitCard>
      <Pane className={styles.scroll}>
        <ObjectPanel
          name={rel.name}
          meta={<StatusDot tone={releaseStatusTone(rel.status)}>{ST[rel.status] ?? rel.status}</StatusDot>}
          facts={[
            { label: D.facts.app, value: <Mono>{rel.application}</Mono> },
            { label: D.facts.targetEnv, value: <Tag>{rel.environment}</Tag> },
            { label: D.facts.artifact, value: <Mono>{`${rel.artifactName}@${rel.artifactVersion}`}</Mono> },
            { label: L.configId, value: <CopyText value={rel.configVersionId} /> },
            { label: D.facts.op, value: R.op[rel.operation] ?? rel.operation },
            { label: D.facts.createdAt, value: <Time value={rel.createdAt} /> },
          ]}
        />
        <div className={s.pad}>
          <NodeProgress nodes={nodes} group={[rel.application, rel.environment].join(" · ")} active={active} choose={setNode} />
        </div>
      </Pane>

      <Pane>
        <CardHead
          title={rel.name}
          line
          extra={
            <HStack>
              {canExec && running && (
                <Button
                  danger
                  loading={act.isPending}
                  onClick={() =>
                    void confirm({
                      title: R.cancelTitle(rel.name),
                      content: R.cancelBody,
                      okText: R.cancel,
                      danger: true,
                      onOk: () => act.mutateAsync("cancel"),
                    })
                  }
                >
                  {R.cancel}
                </Button>
              )}
              {canExec && (rel.status === "failed" || rel.status === "cancelled") && (
                <Button
                  type="primary"
                  loading={act.isPending}
                  onClick={() => {
                    if (prod.isProd) {
                      void confirm({
                        title: R.prodRetryTitle(rel.name),
                        content: R.prodRetryBody,
                        okText: R.retry,
                        ...prod.confirmProps,
                        onOk: () => act.mutateAsync({ action: "retry", confirmEnvironment: prod.confirmEnvironment }),
                      });
                      return;
                    }
                    void act.mutateAsync("retry");
                  }}
                >
                  {R.retry}
                </Button>
              )}
              {canRollback && rel.status === "succeeded" && (
                <Button
                  danger
                  loading={act.isPending}
                  onClick={() =>
                    void confirm({
                      title: prod.isProd ? R.prodRollbackTitle(rel.name) : R.rollbackTitle(rel.name),
                      content: prod.isProd ? R.prodRollbackBody : R.rollbackBody,
                      okText: R.rollback,
                      danger: true,
                      ...prod.confirmProps,
                      onOk: () => act.mutateAsync({ action: "rollback", confirmEnvironment: prod.confirmEnvironment }),
                    })
                  }
                >
                  {R.rollback}
                </Button>
              )}
            </HStack>
          }
        />

        <CardBody scroll>
          <VStack gap={16}>
            <SegmentBar
              total={nodes.length}
              parts={[
                { tone: "success", label: ST.succeeded, count: okCount },
                { tone: "processing", label: ST.running, count: runCount },
                { tone: "error", label: ST.failed, count: failCount },
                { tone: "neutral", label: ST.queued, count: waitCount },
                { tone: "neutral", label: ST.cancelled, count: cancelled },
              ]}
            />
            {active && <TaskCard task={active} clear={() => setNode("")} />}
            <HStack justify="between">
              <SectionTitle>{D.logsTitle}</SectionTitle>
              <HStack>
                {stream.status}
                <Select aria-label={L.eventSource} value={node} onChange={setNode}
                  options={[{ label: L.allNodes, value: "" }, ...nodes.map(n => ({ value: n.id, label: nodeName(n) }))]} />
              </HStack>
            </HStack>
            {logLines.length === 0 ? (
              <EmptyState title={D.noEvents} />
            ) : (
              <LogViewer key={node} lines={logLines} running={running} bordered filename={`release-${rel.id}.log`} ariaLabel={D.logsTitle} />
            )}
          </VStack>
        </CardBody>
      </Pane>
    </SplitCard>
  );
}
