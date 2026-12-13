// 平台升级（DESIGN.md 7.10，P3/P7）：升级遗留卡片、当前版本与候选包检测、L3 启动升级、详情确认与日志、升级历史。
import { useState } from "react";
import { Button, Form, Input, Switch } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardHead, Stack } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { errorText, useAction } from "@/lib/query/action";
import type { Tone } from "@/lib/status";
import {
  adminApi,
  adminKeys,
  usePlatformUpgrades,
  useUpgradeDetail,
  useUpgradeLeftovers,
  type UpgradeHistoryItem,
  type UpgradeLeftoverItem,
} from "../api";
import s from "../admin.module.css";

const UP = msg.admin.upgrade;
const LF = UP.leftovers;
const C = msg.admin.common;

const upgradeTone = (st?: string): Tone => {
  switch (st) {
    case "success":
      return "success";
    case "fail":
      return "error";
    case "waiting":
      return "warning";
    case "queued":
    case "running":
      return "processing";
    default:
      return "neutral";
  }
};

export function UpgradePage() {
  const confirm = useConfirm();
  const [includeResolved, setIncludeResolved] = useState(false);
  const [detailId, setDetailId] = useState<string | null>(null);
  const [resolving, setResolving] = useState<UpgradeLeftoverItem | null>(null);

  const upgrades = usePlatformUpgrades();
  const leftovers = useUpgradeLeftovers(includeResolved);

  const startUpgrade = useAction(() => adminApi.startUpgrade(), {
    invalidate: [adminKeys.upgrades],
    success: UP.started,
    onSuccess: (res) => setDetailId(res.id),
  });

  const confirmUpgrade = useAction((id: string) => adminApi.confirmUpgrade(id), {
    invalidate: [adminKeys.upgrades, adminKeys.upgradeDetail(detailId ?? "")],
    success: UP.confirmed,
  });

  const clearUpgrade = useAction((id: string) => adminApi.clearUpgrade(id), {
    invalidate: [adminKeys.upgrades],
    success: UP.cleared,
  });

  const data = upgrades.data;
  const leftoverData = leftovers.data;
  const showLeftovers = (leftoverData?.unresolvedCount ?? 0) > 0 || includeResolved;

  const historyCols: Column<UpgradeHistoryItem>[] = [
    { key: "ver", title: UP.cols.version, width: 160, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "stage", title: UP.cols.stage, width: 140, render: (_, r) => <Tag outline>{UP.stages[r.stage] ?? r.stage}</Tag> },
    { key: "status", title: UP.cols.status, width: 112, render: (_, r) => <StatusDot tone={upgradeTone(r.status)}>{UP.statuses[r.status] ?? r.status}</StatusDot> },
    { key: "schema", title: UP.cols.schema, width: 100, render: (_, r) => `V${r.schemaVersion}` },
    { key: "created", title: UP.cols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "finished", title: UP.cols.finishedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.finishedAt} /> },
    { key: "msg", title: UP.cols.message, render: (_, r) => r.message || msg.common.empty },
    {
      key: "ops",
      title: UP.cols.actions,
      width: 168,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "detail", label: C.detail, onClick: () => setDetailId(r.id) },
            r.stage === "manualConfirm" && r.status === "waiting"
              ? {
                  key: "confirm",
                  label: UP.confirmInstall,
                  onClick: () =>
                    void confirm({
                      title: UP.confirmInstallTitle(r.version),
                      content: UP.confirmInstallBody,
                      okText: UP.confirmInstall,
                      warning: true,
                      onOk: () => confirmUpgrade.mutateAsync(r.id),
                    }),
                }
              : false,
            r.status === "success" || r.status === "fail"
              ? {
                  key: "clear",
                  label: UP.clear,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: UP.clearTitle(r.version),
                      content: UP.clearBody,
                      okText: UP.clear,
                      danger: true,
                      onOk: () => clearUpgrade.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  const leftoverCols: Column<UpgradeLeftoverItem>[] = [
    { key: "cat", title: LF.cols.category, width: 176, render: (_, r) => <Tag outline>{LF.categories[r.category] ?? (r.category || LF.categories.general)}</Tag> },
    { key: "src", title: LF.cols.source, width: 148, render: (_, r) => <Mono>{r.source}</Mono> },
    { key: "key", title: LF.cols.itemKey, width: 180, render: (_, r) => <Mono>{r.itemKey}</Mono> },
    { key: "reason", title: LF.cols.reason, render: (_, r) => r.reason },
    { key: "at", title: LF.cols.recordedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.recordedAt} /> },
    {
      key: "st",
      title: LF.cols.status,
      width: 100,
      render: (_, r) => (
        <StatusDot tone={r.resolvedAt ? "success" : "warning"}>{r.resolvedAt ? LF.resolved : LF.unresolved}</StatusDot>
      ),
    },
    {
      key: "ops",
      title: LF.cols.actions,
      width: 120,
      render: (_, r) =>
        !r.resolvedAt ? (
          <RowActions actions={[{ key: "resolve", label: LF.resolve, onClick: () => setResolving(r) }]} />
        ) : null,
    },
  ];

  return (
    <Stack>
      {showLeftovers && (
        <Card>
          <CardHead
            title={LF.title(leftoverData?.unresolvedCount ?? 0)}
            sub={LF.desc}
            extra={
              <div className={s.inlineRow}>
                <span className={s.muted}>{LF.showResolved}</span>
                <Switch size="small" checked={includeResolved} onChange={setIncludeResolved} />
              </div>
            }
            line
          />
          <DataTable<UpgradeLeftoverItem>
            inset
            noFoot
            rowKey={(r) => String(r.id)}
            columns={leftoverCols}
            data={leftoverData?.items ?? []}
            query={leftovers}
            empty={{ title: LF.resolved }}
          />
        </Card>
      )}

      <Card>
        <CardHead
          title={UP.currentTitle}
          extra={
            <div className={s.inlineRow}>
              <Button loading={upgrades.isFetching} onClick={() => void upgrades.refetch()}>
                {UP.checkNow}
              </Button>
              {data?.candidateAvailable && (
                <Button
                  type="primary"
                  loading={startUpgrade.isPending}
                  onClick={() =>
                    void confirm({
                      title: UP.startTitle(data.candidateVersion),
                      content: UP.startBody,
                      okText: UP.start,
                      warning: true,
                      typeToConfirm: data.candidateVersion,
                      onOk: () => startUpgrade.mutateAsync(),
                    })
                  }
                >
                  {UP.start}
                </Button>
              )}
            </div>
          }
          line
        />
        <CardBody>
          <Descriptions
            columns={2}
            items={[
              { label: UP.currentBuild, value: data?.currentBuild ? <Mono>{data.currentBuild}</Mono> : msg.common.empty },
              { label: UP.schemaVersion, value: data ? `V${data.schemaVersion}` : msg.common.empty },
              { label: UP.currentDigest, value: data?.currentDigest ? <Mono>{data.currentDigest.slice(0, 16)}</Mono> : msg.common.empty },
              {
                label: UP.candidate,
                value: data?.candidateAvailable ? (
                  <StatusDot tone="success">{UP.candidateReady(data.candidateVersion)}</StatusDot>
                ) : (
                  <span className={s.muted}>{data?.candidateMessage || msg.common.empty}</span>
                ),
              },
            ]}
          />
        </CardBody>
      </Card>

      <Card>
        <CardHead title={UP.historyTitle} line />
        <DataTable<UpgradeHistoryItem>
          inset
          noFoot
          rowKey={(r) => r.id}
          columns={historyCols}
          data={data?.history ?? []}
          query={upgrades}
          empty={{ title: UP.emptyHistory }}
        />
      </Card>

      {detailId && (
        <UpgradeDetailDrawer
          id={detailId}
          onClose={() => setDetailId(null)}
          onConfirm={(ver) =>
            void confirm({
              title: UP.confirmInstallTitle(ver),
              content: UP.confirmInstallBody,
              okText: UP.confirmInstall,
              warning: true,
              onOk: () => confirmUpgrade.mutateAsync(detailId),
            })
          }
        />
      )}

      {resolving && (
        <ResolveLeftoverModal item={resolving} includeResolved={includeResolved} onClose={() => setResolving(null)} />
      )}
    </Stack>
  );
}

function UpgradeDetailDrawer({
  id,
  onClose,
  onConfirm,
}: {
  id: string;
  onClose: () => void;
  onConfirm: (ver: string) => void;
}) {
  const detail = useUpgradeDetail(id);
  const info = detail.data?.info;
  const logs = detail.data?.logs ?? [];
  const waiting = info?.executionStatus === "waiting";

  return (
    <FormDrawer
      open
      size={720}
      title={UP.detailTitle(info?.version ?? "")}
      readOnly={!waiting}
      submitText={waiting ? UP.confirmInstall : C.close}
      onClose={onClose}
      onSubmit={() => {
        if (waiting && info) onConfirm(info.version);
        else onClose();
      }}
    >
      {info && (
        <div className={s.formCard}>
          <Descriptions
            columns={2}
            items={[
              { label: UP.cols.version, value: <Mono>{info.version}</Mono> },
              { label: UP.cols.status, value: <StatusDot tone={upgradeTone(info.executionStatus ?? info.status)}>{UP.statuses[info.executionStatus ?? info.status] ?? info.status}</StatusDot> },
              { label: UP.cols.schema, value: info.schemaVersion ? `V${info.schemaVersion}` : msg.common.empty },
              { label: UP.cols.createdAt, value: <Time value={info.beginTime} /> },
              { label: UP.cols.finishedAt, value: <Time value={info.endTime} /> },
              { label: UP.cols.message, value: info.description, span: 2 },
            ]}
          />
          <div className={s.divider} />
          <h4 className={s.sectionTitle}>{UP.logsTitle}</h4>
          {logs.length === 0 ? (
            <span className={s.muted}>{UP.noLogs}</span>
          ) : (
            <div>
              {logs.map((lg) => (
                <div key={lg.id} className={s.logItem}>
                  <div className={s.logMeta}>
                    <StatusDot tone={upgradeTone(lg.status)}>{UP.statuses[lg.status] ?? lg.status}</StatusDot>
                    <Time value={lg.createTime} />
                  </div>
                  <div>{lg.logText}</div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </FormDrawer>
  );
}

function ResolveLeftoverModal({
  item,
  includeResolved,
  onClose,
}: {
  item: UpgradeLeftoverItem;
  includeResolved: boolean;
  onClose: () => void;
}) {
  const [note, setNote] = useState("");
  const resolve = useAction(() => adminApi.resolveLeftover(item.id, note.trim()), {
    invalidate: [adminKeys.leftovers(includeResolved), adminKeys.upgrades],
    success: LF.resolvedMsg,
    errorToast: false,
    onSuccess: onClose,
  });

  return (
    <FormModal
      open
      width={480}
      title={LF.resolveTitle}
      submitText={LF.resolve}
      submitting={resolve.isPending}
      onClose={onClose}
      onSubmit={() => resolve.mutate()}
    >
      <Form layout="vertical">
        {!!resolve.error && <Notice type="error">{errorText(resolve.error)}</Notice>}
        <Form.Item label={LF.noteLabel}>
          <Input.TextArea rows={3} value={note} onChange={(e) => setNote(e.target.value)} placeholder={LF.notePlaceholder} maxLength={500} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
