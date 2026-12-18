// 发布详情（docs/design/页面设计.md 7.12，P7）：展示目标节点进度与不确定回执提示、实时事件日志，支持终止、重试与回滚。
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button, Select, Skeleton, Tag, Flex, Typography } from "antd";
import { msg } from "@/i18n";
import { usePageCrumbs } from "@/lib/page/meta";
import { LogViewer } from "@/components/Log/LogViewer";
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { isTerminal, labelOf } from "@/lib/status";
import { releaseAction, releaseKeys } from "../api";
import { releaseEventsToLogLines } from "../util";
import { useAccess, type Access } from "../catalog/access";
import { useDetail } from "../records/read";
import { latestSeq, merge, useEarlierEvents, useProgress } from "../records/events";
import L from "../catalog/messages.json";
import { NodeProgress, TaskFacts } from "../nodeSelection/Progress";
import { eventsFor, nodeName } from "../nodeSelection/tasks";
import s from "../release.module.css";
import { ConfirmProvider, CopyText, ErrorState, ForbiddenState, Hint, Mono, Notice, ObjectSummary, Panel, SegmentBar, SplitPanel, StatusBadge, Time, useConfirm } from "@/foundation";

const R = msg.release.releases;
const D = R.detailPage;
const ST = msg.status.release;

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
  const rel = query.data;
  const live = query.isSuccess && !!rel && !isTerminal("release", rel.status);
  const snapshotEvents = useMemo(() => rel?.events ?? [], [rel?.events]);
  const snapshotAfter = useMemo(() => latestSeq(snapshotEvents), [snapshotEvents]);
  const stream = useProgress(access, id, live, snapshotAfter);
  const earlier = useEarlierEvents(access, id, snapshotEvents);
  const clearEarlier = earlier.clear;
  useEffect(() => {
    if (stream.status === L.denied) clearEarlier();
  }, [stream.status, clearEarlier]);
  const [node, setNode] = useState("");
  usePageCrumbs([rel && { label: rel.name }]);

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
  const nodeNameMap = useMemo(() => new Map(nodes.map((n) => [n.nodeId, nodeName(n)])), [nodes]);
  const active = nodes.find(row => row.id === node);
  const logLines = useMemo(() => {
    const events = merge(earlier.items, snapshotEvents, stream.items);
    return releaseEventsToLogLines(active ? eventsFor(events, active) : node ? [] : events, nodeNameMap);
  }, [earlier.items, snapshotEvents, stream.items, node, active, nodeNameMap]);

  if (query.isLoading) {
    return (
      <SplitPanel
        sideWidth="wide"
        side={<div className={s.pad}><Skeleton active /></div>}
      >
        <div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div>
      </SplitPanel>
    );
  }
  if (query.error || !rel) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }

  if (earlier.error === "denied" || stream.status === L.denied || stream.status === L.streamError) {
    const title = earlier.error === "denied" ? L.denied : stream.status;
    return <ErrorState title={title} error={new Error(title)} onRetry={() => {
      void query.refetch().then(result => {
        if (result.isSuccess) {
          earlier.clear();
          stream.retry(latestSeq(result.data?.events ?? []));
        }
      });
    }} />;
  }

  const running = rel.status === "queued" || rel.status === "running";
  const okCount = nodes.filter((n) => n.status === "succeeded").length;
  const runCount = nodes.filter((n) => n.status === "running").length;
  const failCount = nodes.filter((n) => n.status === "failed").length;
  const waitCount = nodes.filter(n => n.status === "queued").length;
  const cancelled = nodes.filter(n => n.status === "cancelled").length;


  return (
    <SplitPanel
      sideWidth="wide"
      side={<>
        <ObjectSummary
          name={rel.name}
          meta={<StatusBadge domain="release" value={rel.status} />}
          facts={[
            { label: D.facts.app, value: <Mono>{rel.application}</Mono> },
            { label: D.facts.targetEnv, value: <Tag>{rel.environment}</Tag> },
            { label: D.facts.artifact, value: <Mono>{`${rel.artifactName}@${rel.artifactVersion}`}</Mono> },
            { label: L.configId, value: <CopyText value={rel.configVersionId} head={8} /> },
            { label: D.facts.op, value: labelOf(R.op, rel.operation, "release.operation") },
            { label: D.facts.createdAt, value: <Time value={rel.createdAt} /> },
          ]}
        />
        <div className={s.pad}>
          <NodeProgress nodes={nodes} group={[rel.application, rel.environment].join(" · ")} active={active} choose={setNode} />
        </div>
      </>}
    >
      {/* 右栏（执行详情 P7）：卡片头是整次发布的进度和操作，日志撑满下面的高度，日志标题和节点范围放在日志工具条里，不再套一个带边框的日志框。 */}
      <Panel
        variant="plain"
        padding="none"
        title={D.progressTitle}
        extra={
          <Flex gap={8} wrap align="center">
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
          </Flex>
        }
      >
        <Flex vertical className={s.logPane}>
          <Flex vertical gap={16} className="hi-pad">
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
            {active && <TaskFacts task={active} />}
            {earlier.error === "error" && (
              <Notice type="error" action={<Button size="small" type="link" onClick={() => void earlier.load()}>{L.retry}</Button>}>
                {L.earlierError}
              </Notice>
            )}
          </Flex>
          {/* 日志区一直在：没有事件时工具条照样能换节点范围、加载早期事件，正文写明原因（DESIGN.md 5.16）。 */}
          <LogViewer
            key={node}
            lines={logLines}
            running={running}
            empty={earlier.canLoad ? L.earlierHint : D.noEvents}
            filename={`release-${rel.id}.log`}
            ariaLabel={D.logsTitle}
            title={
              <Flex gap={8} align="center" wrap>
                <Typography.Text strong>{D.logsTitle}</Typography.Text>
                <Select size="small" aria-label={L.eventSource} value={node} onChange={setNode} popupMatchSelectWidth={false}
                  options={[{ label: L.allNodes, value: "" }, ...nodes.map(n => ({ value: n.id, label: nodeName(n) }))]} />
                {running && <Hint>{stream.status}</Hint>}
                {earlier.canLoad && (
                  <Button size="small" loading={earlier.loading} onClick={() => void earlier.load()}>
                    {earlier.loaded > 0 ? L.loadMoreEarlier : L.loadEarlier}
                  </Button>
                )}
                {earlier.complete && <Hint>{L.earlierLoaded}</Hint>}
              </Flex>
            }
          />
        </Flex>
      </Panel>
    </SplitPanel>
  );
}
