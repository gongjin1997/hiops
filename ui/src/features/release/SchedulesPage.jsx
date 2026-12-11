// 定时任务（P6-07，DESIGN.md 7.14：支持时区、错过策略、暂停/恢复、手工触发与运行历史重放）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  Drawer,
  FormField,
  Input,
  PageCard,
  Select,
  StatusDot,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function SchedulesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [createOpen, setCreateOpen] = useState(false);
  const [historySchedule, setHistorySchedule] = useState(null);
  const [form, setForm] = useState({
    name: "",
    templateId: "",
    cadence: "daily",
    timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || "Asia/Shanghai",
    missedPolicy: "skip",
  });

  const schedulesQ = useQuery(
    ["schedules", activeEnvId],
    () => api.get(envPath(activeEnvId, "/schedules")),
    { enabled: Boolean(activeEnvId) },
  );
  const wfQ = useQuery(
    ["schedules-workflows", activeEnvId],
    () => api.get(envPath(activeEnvId, "/workflows")).catch(() => ({})),
    { enabled: Boolean(activeEnvId) && createOpen },
  );
  const detailQ = useQuery(
    ["schedule-detail", activeEnvId, historySchedule?.id],
    () => api.get(envPath(activeEnvId, `/schedules/${encodeURIComponent(historySchedule.id)}`)),
    { enabled: Boolean(activeEnvId && historySchedule?.id) },
  );

  async function createSchedule() {
    if (!form.name.trim()) {
      toast.warning("请填写定时任务名称");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/schedules"), {
        name: form.name.trim(),
        templateId: form.templateId || undefined,
        cadence: form.cadence,
        timezone: form.timezone,
        missedPolicy: form.missedPolicy,
      }, { idempotent: true });
      toast.success("定时任务已创建");
      setCreateOpen(false);
      schedulesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function scheduleAction(id, action) {
    try {
      await api.post(envPath(activeEnvId, `/schedules/${encodeURIComponent(id)}/${action}`), {}, { idempotent: true });
      toast.success(`已执行：${action}`);
      schedulesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={schedulesQ.updatedAt}
        onRefresh={schedulesQ.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setCreateOpen(true)}>新建定时任务</Button>}
      />
      <DataTable
        loading={schedulesQ.loading}
        error={schedulesQ.error}
        onRetry={schedulesQ.refetch}
        rows={normalizeList(schedulesQ.data)}
        emptyTitle="暂无定时任务"
        columns={[
          { key: "name", title: "任务名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "cadence", title: "周期规则", render: (r) => <Tag>{r.cadence || r.rule || "daily"}</Tag> },
          { key: "timezone", title: "时区", mono: true },
          { key: "nextRunAt", title: "下一次运行", num: true, render: (r) => formatTime(r.nextRunAt) },
          { key: "status", title: "状态", render: (r) => <StatusDot status={r.paused ? "paused" : (r.status || "enabled")} /> },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <div className="actions">
                <Button variant="link" onClick={() => scheduleAction(r.id, "runs")}>立即执行</Button>
                <Button variant="link" onClick={() => scheduleAction(r.id, r.paused ? "resume" : "pause")}>{r.paused ? "恢复" : "暂停"}</Button>
                <Button variant="link" onClick={() => setHistorySchedule(r)}>运行历史</Button>
              </div>
            ),
          },
        ]}
      />

      <Drawer
        open={createOpen}
        title="新建定时任务"
        onClose={() => setCreateOpen(false)}
        footer={(
          <>
            <Button onClick={() => setCreateOpen(false)}>取消</Button>
            <Button variant="primary" onClick={createSchedule}>保存任务</Button>
          </>
        )}
      >
        <FormField label="任务名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="工作流模板">
          <Select
            value={form.templateId}
            placeholder="选择工作流模板"
            onChange={(e) => setForm({ ...form, templateId: e.target.value })}
            options={normalizeList(wfQ.data?.templates).map((t) => ({ value: t.id, label: t.name }))}
          />
        </FormField>
        <FormField label="执行规则">
          <Select
            value={form.cadence}
            onChange={(e) => setForm({ ...form, cadence: e.target.value })}
            options={[{ value: "once", label: "执行一次" }, { value: "daily", label: "每日执行" }]}
          />
        </FormField>
        <FormField label="计划时区（IANA）" required><Input value={form.timezone} onChange={(e) => setForm({ ...form, timezone: e.target.value })} /></FormField>
        <FormField label="错过时点处理">
          <Select
            value={form.missedPolicy}
            onChange={(e) => setForm({ ...form, missedPolicy: e.target.value })}
            options={[{ value: "skip", label: "跳过" }, { value: "run_latest", label: "执行最近一次" }]}
          />
        </FormField>
      </Drawer>

      <Drawer
        open={Boolean(historySchedule)}
        title={`运行历史 · ${historySchedule?.name || ""}`}
        onClose={() => setHistorySchedule(null)}
      >
        <DataTable
          loading={detailQ.loading}
          rows={normalizeList(detailQ.data?.occurrences)}
          emptyTitle="暂无触发历史"
          columns={[
            { key: "id", title: "触发编号", mono: true },
            { key: "scheduledFor", title: "计划时间", num: true, render: (r) => formatTime(r.scheduledFor || r.createdAt) },
            { key: "status", title: "结果", render: (r) => <StatusDot status={r.status} /> },
            {
              key: "actions",
              title: "操作",
              render: (r) => (
                <Button
                  variant="link"
                  onClick={async () => {
                    try {
                      await api.post(envPath(activeEnvId, `/schedules/${encodeURIComponent(historySchedule.id)}/runs/${encodeURIComponent(r.id)}/replay`), {}, { idempotent: true });
                      toast.success("已发起重放受理");
                      detailQ.refetch();
                    } catch (err) { toast.error(err.message); }
                  }}
                >
                  重新受理
                </Button>
              ),
            },
          ]}
        />
      </Drawer>
    </PageCard>
  );
}
