import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { App, Button, ConfigProvider } from "antd";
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
import { useMe } from "@/lib/auth";
import { adminKeys } from "../api";
import F from "../notificationMessages.json";
import { notify as N } from "../integrationMessages.json";
import { availableKinds, canTest, notifications, testSummary, type Channel, type ChannelList, type TestResult } from "../notifications";
import type { NotificationModel } from "../useNotificationChannels";
import { integrationTone } from "../util";
import { ChannelDetails, NotificationDrawer, purposeText } from "./NotificationDrawer";
import s from "../admin.module.css";

const C = msg.admin.common;

function testLabel(item: Channel, result: TestResult | undefined | null, pending: boolean) {
  if (!item.enabled) return <StatusDot tone="neutral">{C.disabled}</StatusDot>;
  if (result?.retry === "scheduled") return <StatusDot tone="warning">{F.scheduled}</StatusDot>;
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

export function NotificationSection(props: Props) {
  const me = useMe();
  const user = me.data?.user;
  if (!user || me.error || props.model.denied) return null;
  return <ConfirmProvider key={JSON.stringify([user.id, props.model.write])}>
    <ConfigProvider drawer={{ styles: { wrapper: { maxWidth: "calc(100% - var(--hi-space-16))" } } }}>
      <ChannelSection {...props} userId={user.id} />
    </ConfigProvider>
  </ConfirmProvider>;
}

function ChannelSection({ model, list, summary, statusError, userId }: Props & { userId: string }) {
  const { write, attempt, refreshing } = model;
  const header = useRef<HTMLDivElement>(null);
  // 分栏卡片在小屏改为纵排。当前分区按内容高度排版，避免填充栏的零基准高度裁掉表格。
  useLayoutEffect(() => {
    const pane = header.current?.parentElement;
    if (!pane) return;
    const basis = pane.style.flexBasis;
    pane.style.flexBasis = "auto";
    return () => { pane.style.flexBasis = basis; };
  }, []);
  const kinds = availableKinds(list);
  const address = useQuery({
    queryKey: [...adminKeys.settingsAll, "notification-links", userId],
    queryFn: ({ signal }) => notifications.linkState(signal),
    staleTime: 0, gcTime: 0, retry: false,
  });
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
    if (write && !details && (!item || kinds.includes(item.kind))) setEditor(item ?? "new");
    else setView(item?.id);
  };
  const send = async (item: Channel) => {
    const ok = await confirm({
      title: N.send + msg.common.titleSep + item.name, okText: N.send,
      content: <div className={s.formCard}>
        <span>{N.sendHint}</span>
        <Descriptions columns={1} items={[{ label: N.kind, value: F.kinds[item.kind] }, { label: N.host, value: item.urlHost }]} />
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
    { key: "kind", title: N.kind, width: 148, keepWidth: true, priority: 1, render: (_, c) => <Tag outline>{F.kinds[c.kind]}</Tag> },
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
      const editable = write && kinds.includes(c.kind);
      const result = resultOf(c);
      const local = attemptFor(c);
      const reread = local?.testId && !local.result ? local.testId :
        result && (result.status === "pending" || result.status === "unknown") ? result.testId : undefined;
      return <RowActions actions={[
        { key: "edit", label: editable ? C.edit : msg.common.view, onClick: () => show(c) },
        editable && {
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
    <div ref={header}>
      <Toolbar onRefresh={() => { void model.refresh(); void address.refetch(); }}
        refreshing={refreshing || address.isFetching} actions={list.items.length > 0 && add}>
        <span>{N.enabledCount} {enabled}</span>
        {summary && <StatusDot tone={integrationTone(summary)}>{C.statusLabels[summary]}</StatusDot>}
      </Toolbar>
    </div>
    {!address.isFetching && address.data === "missing" && (
      <div className={s.noticePad}>
        <Notice type="warning">
          <div className={s.inlineRow}>
            <span style={{ textWrap: "balance" }}>{F.missing}</span>
            {write && <Link className={s.crumbBtn} to="/console/admin/integrations/runtime"><u>{F.runtime}</u></Link>}
          </div>
        </Notice>
      </div>
    )}
    {!address.isFetching && (address.data === "unknown" || address.data === "denied") && (
      <div className={s.noticePad}>
        <Notice action={address.data === "unknown" && <RowAction onClick={() => void address.refetch()}>{F.retry}</RowAction>}>
          {address.data === "denied" ? F.noAccess : F.unknown}
        </Notice>
      </div>
    )}
    {(!!model.error || statusError) && (
      <div className={s.noticePad}><Notice type="error" action={<RowAction onClick={() => void model.refresh()}>{N.retry}</RowAction>}>{N.unavailable}</Notice></div>
    )}
    {issue && <div className={s.noticePad}>
      <Notice type={attempt?.busy ? "info" : received ? "success" : failed ? "error" : "warning"} title={<span className={s.channelLabel}>{issue.name}</span>}>
        <span className={s.channelLabel}>{attempt?.busy && !result?.retry ? attempt.testId ? N.accepted : C.testing :
          attempt?.message ?? (result ? testSummary(issue, result) : N.unknown)}</span>
        {result && <> <Time value={result.finishedAt ?? result.createdAt} /></>}
        {number && <> <span className={s.channelNumber}>{N.requestId} <CopyText value={number} /></span></>}
      </Notice>
    </div>}
    <DataTable<Channel> ariaLabel={N.title} data={list.items} columns={columns} query={{ ...LOADED, isFetching: refreshing }}
      rowKey={(c) => c.id} empty={{ title: N.empty, description: write ? F.empty : N.readOnly, action: add }} />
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
