import { useEffect, useRef, useState } from "react";
import { App, Button } from "antd";
import { Plus } from "lucide-react";
import { DataTable, LOADED, RowActions, TIME_WIDTH, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Time } from "@/components/Display/Display";
import { RowAction } from "@/components/IconButton/IconButton";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { msg } from "@/i18n";
import { notify as N } from "../integrationMessages.json";
import { canTest, type Channel, type ChannelList, type TestResult } from "../notifications";
import type { NotificationModel } from "../useNotificationChannels";
import { integrationTone } from "../util";
import { ChannelDetails, NotificationDrawer, purposeText } from "./NotificationDrawer";
import s from "../admin.module.css";

const C = msg.admin.common;

function testLabel(item: Channel, result: TestResult | undefined | null, pending: boolean) {
  if (!item.enabled) return <StatusDot tone="neutral">{C.disabled}</StatusDot>;
  if (pending) return <StatusDot tone="warning">{N.pending}</StatusDot>;
  if (!result) return <StatusDot tone="neutral">{N.untested}</StatusDot>;
  if (result.status === "failed") return <StatusDot tone="error">{N.failed}</StatusDot>;
  if (result.status === "succeeded") return <StatusDot tone="success">{N.received}</StatusDot>;
  return <StatusDot tone="warning">{N.pending}</StatusDot>;
}

interface Props {
  model: NotificationModel;
  list: ChannelList;
  summary?: string;
  statusError: boolean;
}

export function NotificationSection({ model, list, summary, statusError }: Props) {
  const { write, attempt, refreshing } = model;
  const [editor, setEditor] = useState<Channel | "new">();
  const [view, setView] = useState<string>();
  const [saved, setSaved] = useState<string>();
  const row = useRef<HTMLSpanElement>(null);
  const { message } = App.useApp();
  const confirm = useConfirm();
  const returnFocus = useRef<HTMLElement | null>(null);

  useEffect(() => {
    if (!editor && !view) {
      const target = saved ? row.current?.closest("button") : returnFocus.current;
      target?.focus();
      returnFocus.current = null;
    }
  }, [editor, view, saved]);

  const show = (item?: Channel, details = false) => {
    returnFocus.current = document.activeElement as HTMLElement;
    setSaved(undefined);
    if (write && !details) setEditor(item ?? "new");
    else setView(item?.id);
  };
  const send = async (item: Channel) => {
    const ok = await confirm({
      title: N.send + msg.common.titleSep + item.name, okText: N.send,
      content: <div className={s.formCard}>
        <span>{N.sendHint}</span>
        <Descriptions columns={1} items={[{ label: N.host, value: item.urlHost }]} />
      </div>,
    });
    if (ok) await model.test(item);
  };
  const add = write && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => show()}>{N.add}</Button>;
  const attemptFor = (c: Channel) => attempt?.channel.id === c.id ? attempt : undefined;
  const resultOf = (c: Channel) => {
    const local = attemptFor(c);
    return local ? local.result : c.lastTest;
  };
  const columns: Column<Channel>[] = [
    { key: "name", title: N.name, render: (_, c) => (
      <RowAction className={s.channelName} title={c.name} onClick={() => show(c, true)}>
        <span ref={saved === c.id ? row : undefined}>{c.name}</span>
      </RowAction>
    ) },
    { key: "purposes", width: 124, title: N.purposes, render: (_, c) => purposeText(c.purposes) },
    { key: "status", width: 152, keepWidth: true, title: N.test, render: (_, c) => {
      const local = attemptFor(c);
      return testLabel(c, resultOf(c), !!local && (local.busy || !!local.message));
    } },
    { key: "time", width: TIME_WIDTH, keepWidth: true, priority: 3, title: C.lastTestedAt, render: (_, c) => {
      const result = resultOf(c);
      return <Time value={result?.finishedAt ?? result?.createdAt} />;
    } },
    { key: "ops", width: write ? 150 : 76, title: C.actions, render: (_, c) => {
      const result = resultOf(c);
      const local = attemptFor(c);
      const reread = local?.testId && !local.result ? local.testId :
        result && (result.status === "pending" || result.status === "unknown") ? result.testId : undefined;
      return <RowActions actions={[
        { key: "edit", label: write ? C.edit : msg.common.view, onClick: () => show(c) },
        write && {
          key: "send", label: reread ? N.readResult : result?.status === "failed" || local?.message ? N.retryTest : N.send,
          disabled: !!attempt?.busy || !canTest(c), disabledReason: attempt?.busy ? N.testing : N.incomplete,
          onClick: () => reread ? void model.test(c, reread) : void send(c),
        },
      ]} />;
    } },
  ];
  const detail = list.items.find((c) => c.id === view);
  const issue = attempt?.channel ?? list.items.find((c) => c.lastTest && c.lastTest.status !== "succeeded");
  const result = issue && resultOf(issue);
  const number = attempt?.requestId || result?.requestId;
  const received = !attempt?.message && !attempt?.busy && result?.status === "succeeded";
  const failed = result?.status === "failed";
  const enabled = list.items.filter((c) => c.enabled).length;

  return <>
    <Toolbar onRefresh={() => void model.refresh()} refreshing={refreshing} actions={list.items.length > 0 && add}>
      <Tag>{N.webhook}</Tag>
      <span>{N.enabledCount} {enabled}</span>
      {summary && <StatusDot tone={integrationTone(summary)}>{C.statusLabels[summary]}</StatusDot>}
    </Toolbar>
    {(!!model.error || statusError) && (
      <div className={s.noticePad}><Notice type="error" action={<RowAction onClick={() => void model.refresh()}>{N.retry}</RowAction>}>{N.unavailable}</Notice></div>
    )}
    {issue && <div className={s.noticePad}>
      <Notice type={attempt?.busy ? "info" : received ? "success" : failed ? "error" : "warning"} title={<span className={s.channelLabel}>{issue.name}</span>}>
        {attempt?.busy ? attempt.testId ? N.accepted : C.testing :
          attempt?.message ?? (received ? N.received : failed ? N.failedHint : N.unknown)}
        {result && <> <Time value={result.finishedAt ?? result.createdAt} /></>}
        {number && <> <span className={s.channelNumber}>{N.requestId} <CopyText value={number} /></span></>}
      </Notice>
    </div>}
    <DataTable<Channel> ariaLabel={N.title} data={list.items} columns={columns} query={{ ...LOADED, isFetching: refreshing }}
      rowKey={(c) => c.id} empty={{ title: N.empty, description: write ? N.first : N.readOnly, action: add }} />
    {/* 确认层与抽屉同寿命，避免重开时旧确认层被新抽屉挡住。 */}
    {write && editor && <ConfirmProvider><NotificationDrawer original={editor === "new" ? undefined : editor} list={list}
      model={model} onClose={() => setEditor(undefined)} onSaved={(item, confirmed) => {
        setEditor(undefined);
        if (confirmed) {
          setSaved(item.id);
          void message.success(N.saved);
        } else void message.warning(N.saveRefresh);
      }} /></ConfirmProvider>}
    {detail && <FormDrawer open readOnly title={N.view} onClose={() => setView(undefined)} onSubmit={() => undefined}>
      <ChannelDetails item={detail} />
    </FormDrawer>}
  </>;
}
