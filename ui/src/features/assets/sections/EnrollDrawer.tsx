// 主机接入抽屉（DESIGN.md 7.13、5.32）：签发一次性接入凭证、提供 Go Agent 下载与目标机命令，并列出接入记录。
import { useLayoutEffect, useState } from "react";
import { App, Button, Form, Input, Steps } from "antd";
import { Copy, Download } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { EnvironmentCandidate } from "@/components/EnvironmentCandidate/EnvironmentCandidate";
import { useCandidateCheck, type Selection } from "@/components/EnvironmentCandidate/api";
import { Mono, Time } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { OneTimeSecret } from "@/components/Overlay/OneTimeSecret";
import { StatusDot } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { formatTime } from "@/lib/format";
import { errorText, useAction } from "@/lib/query/action";
import {
  agentDownloadUrl,
  assetKeys,
  issueEnrollment,
  revokeEnrollment,
  useEnrollments,
  type Enrollment,
} from "../api";
import { buildEnrollCommand, buildEnrollTicket, enrollmentFilename, enrollmentTone, isValidIpAddress } from "../util";
import s from "../assets.module.css";

const E = msg.assets.enroll;

interface EnrollProps {
  env: string;
  open: boolean;
  prefill?: { name?: string; address?: string; nodeId?: string };
  onClose: () => void;
}

interface EnrollValues {
  name: string;
  address: string;
  environment: Selection;
}

export function EnrollDrawer(props: EnrollProps) {
  const { env, prefill, open } = props;
  const scope = JSON.stringify([env, prefill?.nodeId, prefill?.name, prefill?.address, open]);
  return <ConfirmProvider key={scope}><EnvironmentEnrollment {...props} /></ConfirmProvider>;
}

// 仅复制原有的固定路径命令。此组件不接收签发记录或票据。
function TargetCommand() {
  const { message } = App.useApp();
  const command = buildEnrollCommand(window.location.origin);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(command);
      void message.success(msg.common.copied);
    } catch {
      void message.error(E.copyFailed);
    }
  };
  return (
    <>
      <div className={s.sectionHead}>
        <h4 className={s.sectionTitle}>{E.steps}</h4>
        <Button size="small" icon={<Copy size={14} aria-hidden />} onClick={() => void copy()}>{E.copyCommand}</Button>
      </div>
      <pre className={s.cmdBox} tabIndex={0} aria-label={E.steps}>{command}</pre>
    </>
  );
}

function EnvironmentEnrollment({ env, open, prefill, onClose }: EnrollProps) {
  const confirm = useConfirm();
  const perms = usePermissions(env);
  const [form] = Form.useForm<EnrollValues>();
  const [issued, setIssued] = useState<{ id: string; expiresAt: string; ticket: string | null } | null>(null);
  const [expired, setExpired] = useState(false);
  const enrollments = useEnrollments(env, open);
  const checkCandidates = useCandidateCheck(env, open && perms.all("node.agent:write", "env.settings:read"));

  const origin = window.location.origin;
  const issuedId = issued?.id;
  const expiresAt = issued ? Date.parse(issued.expiresAt) : NaN;
  const status = issuedId && enrollments.data?.find(item => item.id === issuedId)?.status;

  // 列表只返回近期记录，缺行不能推断撤销。到期时连同父状态一起清除。
  useLayoutEffect(() => {
    if (!issuedId) return;
    const clear = (timedOut: boolean) => {
      setIssued(null);
      setExpired(timedOut);
    };
    if (status && status !== "issued") {
      clear(status === "expired");
      return;
    }
    if (!Number.isFinite(expiresAt)) return;
    const remaining = expiresAt - Date.now();
    if (remaining <= 0) {
      clear(true);
      return;
    }
    const timer = window.setTimeout(() => clear(true), remaining);
    return () => window.clearTimeout(timer);
  }, [issuedId, expiresAt, status]);

  const issue = useAction(
    async (vals: EnrollValues) => {
      await checkCandidates(vals.environment);
      const record = await issueEnrollment(env, {
        name: vals.name.trim(),
        address: vals.address.trim(),
        environment: vals.environment.id,
        nodeId: prefill?.nodeId,
      });
      // 票据仅留在当前抽屉，不把签发响应存入共享的 mutation 缓存。
      const bound = record.environment === vals.environment.id && (!prefill?.nodeId || record.nodeId === prefill.nodeId);
      setExpired(false);
      setIssued({ id: record.id, expiresAt: record.expiresAt, ticket: bound ? buildEnrollTicket(origin, record) : null });
    },
    {
      form,
      invalidate: [assetKeys.enrollments(env), assetKeys.nodes(env), assetKeys.hosts(env)],
      errorToast: false,
    },
  );

  const revoke = useAction(async (id: string) => {
    await revokeEnrollment(env, id);
    // 撤销已成功时不等待记录列表刷新。
    setIssued(current => current?.id === id ? null : current);
  }, {
    invalidate: [assetKeys.enrollments(env)],
    success: E.revoked,
    errorToast: false,
  });

  const isHttp = origin.startsWith("http://");
  const needsConfirmation = !!issued?.ticket;
  const close = async () => {
    if (issue.isPending) return;
    if (needsConfirmation && expiresAt > Date.now() &&
        !(await confirm({ title: E.closeTitle, content: E.closeBody, okText: E.done }))) return;
    issue.reset();
    setIssued(null);
    onClose();
  };

  const cols: Column<Enrollment>[] = [
    { key: "name", title: E.cols.host, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "addr", title: E.cols.address, width: 140, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: "target", title: E.cols.target, width: 112, render: (_, r) => r.environment || msg.common.empty },
    { key: "status", title: E.cols.status, width: 100, render: (_, r) => <StatusDot tone={enrollmentTone(r.status)}>{r.status}</StatusDot> },
    { key: "exp", title: E.cols.expires, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.expiresAt} /> },
    {
      key: "ops",
      title: E.cols.actions,
      width: 84,
      render: (_, r) =>
        r.status === "issued" ? (
          <RowActions
            actions={[
              {
                key: "revoke",
                label: E.revoke,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: E.revokeTitle(r.name),
                    content: E.revokeBody,
                    okText: E.revoke,
                    danger: true,
                    onOk: () => revoke.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <FormDrawer
      open={open}
      size={720}
      title={E.title}
      submitText={issued ? E.done : E.next}
      submitting={issue.isPending}
      error={issue.isError ? errorText(issue.error) : undefined}
      onClose={close}
      onSubmit={() => issued ? close() : form.submit()}
    >
      <div className={s.stack}>
        <Steps size="small" current={issued ? 1 : 0} items={[{ title: E.step1 }, { title: E.step2 }]} />
        {expired && <Notice type="warning">{msg.common.expired}</Notice>}
        {!issued ? (
          <Form
            form={form}
            layout="vertical"
            clearOnDestroy
            initialValues={{ name: prefill?.name, address: prefill?.address }}
            disabled={issue.isPending}
            onFinish={values => { if (!issue.isPending) issue.mutate(values); }}
            scrollToFirstError={{ focus: true }}
          >
            <Form.Item name="name" label={E.name} rules={[{ required: true, message: E.invalid }]}>
              <Input maxLength={64} />
            </Form.Item>
            <Form.Item
              name="address"
              label={E.address}
              rules={[{ required: true, validator: (_, v: string) => (isValidIpAddress(v ?? "") ? Promise.resolve() : Promise.reject(new Error(E.invalid))) }]}
            >
              <Input maxLength={64} />
            </Form.Item>
            <EnvironmentCandidate env={env} field="environment" />
          </Form>
        ) : (
          <div className={s.stack}>
            {issued.ticket ? (
              <OneTimeSecret
                secret={issued.ticket}
                warning={E.warning(formatTime(issued.expiresAt))}
                expiresAt={expiresAt}
                filename={enrollmentFilename}
                command={<>
                  <div className={s.inlineRow}>
                    <a href={agentDownloadUrl(env)} download>
                      <Button icon={<Download size={14} aria-hidden />}>{E.downloadAgent}</Button>
                    </a>
                  </div>
                  {isHttp && <Notice type="warning">{E.httpNote}</Notice>}
                  <Notice type="info">{E.stepsNote}</Notice>
                  <TargetCommand />
                </>}
              />
            ) : <Notice type="warning">{E.ticketUnavailable}</Notice>}
          </div>
        )}

        <div className={s.sectionHead}>
          <h4 className={s.sectionTitle}>{E.records}</h4>
        </div>
        <DataTable<Enrollment>
          inset
          noFoot
          density="compact"
          rowKey={(r) => r.id}
          columns={cols}
          data={enrollments.data ?? []}
          query={enrollments}
          empty={{ title: E.emptyRecords }}
        />
      </div>
    </FormDrawer>
  );
}
