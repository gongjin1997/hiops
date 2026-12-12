// 定时任务（DESIGN.md 7.14，P6-07）：按时区（默认 Asia/Shanghai）与频次定时调度编排模板，支持暂停、恢复、立即执行与触发记录重放。
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { Button, DatePicker, Form, Input, Select, Tooltip } from "antd";
import dayjs, { type Dayjs } from "dayjs";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { Grid } from "@/components/Layout/Layout";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions, useSiteTimezone } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  createSchedule,
  pauseSchedule,
  releaseKeys,
  replayScheduleOccurrence,
  resumeSchedule,
  runScheduleNow,
  useScheduleDetail,
  useSchedules,
  useWorkflows,
  type FlowTemplateRow,
  type ScheduleOccurrence,
  type ScheduleRecord,
} from "../api";
import { formatLocalStartDisplay, scheduleStateTone, timezoneLabel } from "../util";
import s from "../release.module.css";

const S = msg.release.schedules;
const ST = msg.release.scheduleState;
const OST = msg.release.occState;

const TIMEZONES = Object.keys(S.timezones);

interface ScheduleFormValues {
  name: string;
  templateKey: string;
  kind: "once" | "daily";
  timezone: string;
  localStart: Dayjs;
  missedPolicy: "skip" | "latest";
}

export function SchedulesPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const siteTimezone = useSiteTimezone();
  const list = useListState();
  const canWrite = perms.has("flow.schedule:write");
  const canExec = perms.has("flow.workflow:execute");

  const query = useSchedules(env);
  const workflows = useWorkflows(env);

  const [createOpen, setCreateOpen] = useState(false);
  const [form] = Form.useForm<ScheduleFormValues>();

  const [historyTarget, setHistoryTarget] = useState<ScheduleRecord | null>(null);
  const detailQuery = useScheduleDetail(env, historyTarget?.id);

  const [runTarget, setRunTarget] = useState<{ schedule: ScheduleRecord; occId?: string } | null>(null);
  const [runReason, setRunReason] = useState("");

  const latestTemplates = useMemo(() => {
    const map = new Map<string, FlowTemplateRow>();
    for (const t of workflows.data?.templates ?? []) {
      const cur = map.get(t.id);
      if (!cur || t.revision > cur.revision) map.set(t.id, t);
    }
    return [...map.values()];
  }, [workflows.data]);

  const create = useAction(
    (v: ScheduleFormValues) => {
      const [templateId, revStr] = v.templateKey.split(":");
      return createSchedule(env, {
        name: v.name.trim(),
        templateId: templateId ?? "",
        revision: Number(revStr || 1),
        kind: v.kind,
        timezone: v.timezone,
        localStart: v.localStart.format("YYYY-MM-DDTHH:mm"),
        missedPolicy: v.missedPolicy,
        bindings: {},
      });
    },
    {
      invalidate: [releaseKeys.schedules(env)],
      success: S.created,
      onSuccess: () => {
        setCreateOpen(false);
        form.resetFields();
      },
    },
  );

  const pause = useAction((id: string) => pauseSchedule(env, id), {
    invalidate: [releaseKeys.schedules(env)],
    success: S.paused,
  });
  const resume = useAction((id: string) => resumeSchedule(env, id), {
    invalidate: [releaseKeys.schedules(env)],
    success: S.resumed,
  });
  const trigger = useAction(
    ({ scheduleId, occId, reason }: { scheduleId: string; occId?: string; reason: string }) =>
      occId ? replayScheduleOccurrence(env, scheduleId, occId, reason) : runScheduleNow(env, scheduleId, reason),
    {
      invalidate: [releaseKeys.schedules(env), ...(historyTarget ? [releaseKeys.schedule(env, historyTarget.id)] : [])],
      success: S.triggered,
      onSuccess: () => {
        setRunTarget(null);
        setRunReason("");
      },
    },
  );

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => !kw || r.name.toLowerCase().includes(kw) || r.templateName.toLowerCase().includes(kw));
  }, [query.data, list.q]);

  const cols: Column<ScheduleRecord>[] = [
    { key: "name", title: S.cols.name, dataIndex: "name" },
    { key: "tpl", title: S.cols.template, render: (_, r) => `${r.templateName} (v${r.revision})` },
    { key: "rule", title: S.cols.rule, width: 196, render: (_, r) => `${S.kind[r.kind] ?? r.kind} · ${formatLocalStartDisplay(r.localStart)}` },
    { key: "tz", title: S.cols.timezone, width: 168, render: (_, r) => <Tooltip title={r.timezone}><span>{timezoneLabel(r.timezone)}</span></Tooltip> },
    { key: "next", title: S.cols.nextRun, width: 176, render: (_, r) => <Time value={r.nextRunAt} /> },
    {
      key: "st",
      title: S.cols.state,
      width: 108,
      render: (_, r) => <StatusDot tone={scheduleStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    {
      key: "ops",
      title: S.cols.actions,
      width: 240,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "hist", label: S.history, onClick: () => setHistoryTarget(r) },
            canExec ? { key: "run", label: S.runNow, onClick: () => setRunTarget({ schedule: r }) } : false,
            canWrite && r.state === "active" ? { key: "pause", label: S.pause, onClick: () => void pause.mutateAsync(r.id) } : false,
            canWrite && r.state === "paused" ? { key: "res", label: S.resume, onClick: () => void resume.mutateAsync(r.id) } : false,
          ]}
        />
      ),
    },
  ];

  const occCols: Column<ScheduleOccurrence>[] = [
    { key: "tr", title: S.occCols.trigger, width: 100, render: (_, r) => <Tag>{S.triggerKind[r.trigger] ?? r.trigger}</Tag> },
    { key: "at", title: S.occCols.scheduledAt, width: 168, render: (_, r) => <Time value={r.scheduledAt} /> },
    {
      key: "st",
      title: S.occCols.state,
      width: 100,
      render: (_, r) => <StatusDot tone={scheduleStateTone(r.state)}>{OST[r.state] ?? r.state}</StatusDot>,
    },
    {
      key: "run",
      title: S.occCols.run,
      width: 140,
      render: (_, r) =>
        r.workflowRunId ? <Link to={envHref(env, `release/workflows/runs/${enc(r.workflowRunId)}`)}><Mono>{r.workflowRunId}</Mono></Link> : msg.common.empty,
    },
    { key: "msg", title: S.occCols.reason, render: (_, r) => r.blockedReason || r.reason || msg.common.empty, ellipsis: true },
    {
      key: "ops",
      title: S.occCols.actions,
      width: 96,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec && historyTarget && r.state !== "started"
              ? { key: "rep", label: S.replay, onClick: () => setRunTarget({ schedule: historyTarget, occId: r.id }) }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: S.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                form.resetFields();
                form.setFieldsValue({ kind: "daily", timezone: siteTimezone, localStart: dayjs().add(30, "minute").second(0), missedPolicy: "skip" });
                setCreateOpen(true);
              }}
            >
              {S.create}
            </Button>
          ) : undefined
        }
      />
      <DataTable<ScheduleRecord>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: S.noMatch } : { title: S.empty, description: S.emptyDesc }}
      />

      <FormDrawer
        open={createOpen}
        title={S.createTitle}
        size={480}
        submitting={create.isPending}
        onClose={() => setCreateOpen(false)}
        onSubmit={async () => {
          const v = await form.validateFields();
          await create.mutateAsync(v);
        }}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={S.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="templateKey" label={S.template} rules={[{ required: true }]}>
            <Select
              showSearch
              optionFilterProp="label"
              options={latestTemplates.map((t) => ({ value: `${t.id}:${t.revision}`, label: `${t.name} (v${t.revision})` }))}
            />
          </Form.Item>
          <Grid cols={2}>
            <Form.Item name="kind" label={S.ruleKind} rules={[{ required: true }]}>
              <Select options={Object.entries(S.kind).map(([value, label]) => ({ value, label }))} />
            </Form.Item>
            <Form.Item name="timezone" label={S.timezone} rules={[{ required: true }]}>
              <Select
                showSearch
                optionFilterProp="label"
                options={TIMEZONES.map((z) => ({ value: z, label: timezoneLabel(z) }))}
              />
            </Form.Item>
          </Grid>
          <Form.Item name="localStart" label={S.localStart} extra={S.localStartHelp} rules={[{ required: true }]}>
            <DatePicker
              showTime={{ format: "HH:mm" }}
              format="YYYY-MM-DD HH:mm"
              placeholder={S.localStartPlaceholder}
              className={s.fullWidth}
            />
          </Form.Item>
          <Form.Item name="missedPolicy" label={S.missedPolicy} rules={[{ required: true }]}>
            <Select options={Object.entries(S.missed).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
        </Form>
      </FormDrawer>

      <FormDrawer
        open={historyTarget !== null}
        title={historyTarget ? S.historyTitle(historyTarget.name) : ""}
        size={720}
        readOnly
        onClose={() => setHistoryTarget(null)}
        onSubmit={() => setHistoryTarget(null)}
      >
        <DataTable<ScheduleOccurrence>
          columns={occCols}
          data={detailQuery.data?.occurrences ?? []}
          rowKey={(r) => r.id}
          query={detailQuery}
          empty={{ title: S.noOccs }}
        />
      </FormDrawer>

      <FormModal
        open={runTarget !== null}
        title={runTarget ? (runTarget.occId ? S.replay : `${S.runNow} · ${runTarget.schedule.name}`) : ""}
        submitText={runTarget?.occId ? S.replay : S.runNow}
        submitting={trigger.isPending}
        onClose={() => {
          setRunTarget(null);
          setRunReason("");
        }}
        onSubmit={() => {
          if (!runTarget || runReason.trim().length < 2) return;
          void trigger.mutateAsync({ scheduleId: runTarget.schedule.id, occId: runTarget.occId, reason: runReason.trim() });
        }}
      >
        <Input.TextArea rows={3} value={runReason} onChange={(e) => setRunReason(e.target.value)} placeholder={S.triggerReason} />
      </FormModal>
    </Card>
  );
}
