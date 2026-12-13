// 主机接入抽屉（DESIGN.md 7.13、5.32）：签发一次性接入凭证、提供 Go Agent 下载与目标机命令，并列出接入记录。
import { useState } from "react";
import { Button, Form, Input, Steps } from "antd";
import { Download } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { EnvironmentCandidate } from "@/components/EnvironmentCandidate/EnvironmentCandidate";
import { useCandidateCheck, type Selection } from "@/components/EnvironmentCandidate/api";
import { Mono, Time } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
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
import { buildEnrollCommand, enrollmentTone, isValidIpAddress } from "../util";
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
  return <EnvironmentEnrollment key={JSON.stringify([props.env, props.prefill?.nodeId])} {...props} />;
}

function EnvironmentEnrollment({ env, open, prefill, onClose }: EnrollProps) {
  const confirm = useConfirm();
  const perms = usePermissions(env);
  const [form] = Form.useForm<EnrollValues>();
  const [issued, setIssued] = useState<Enrollment | null>(null);
  const enrollments = useEnrollments(env, open);
  const checkCandidates = useCandidateCheck(env, open && perms.all("node.agent:write", "env.settings:read"));

  const issue = useAction(
    async (vals: EnrollValues) => {
      await checkCandidates(vals.environment);
      return issueEnrollment(env, {
        name: vals.name.trim(),
        address: vals.address.trim(),
        environment: vals.environment.id,
        nodeId: prefill?.nodeId,
      });
    },
    {
      form,
      invalidate: [assetKeys.enrollments(env), assetKeys.nodes(env), assetKeys.hosts(env)],
      errorToast: false,
      onSuccess: (res) => setIssued(res),
    },
  );

  const revoke = useAction((id: string) => revokeEnrollment(env, id), {
    invalidate: [assetKeys.enrollments(env)],
    success: E.revoked,
  });

  const close = () => {
    if (issue.isPending) return;
    issue.reset();
    setIssued(null);
    onClose();
  };

  const origin = typeof window !== "undefined" ? window.location.origin : "https://ops.example.com";
  const isHttp = origin.startsWith("http://");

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
            {issued.token && (
              <OneTimeSecret
                secret={issued.token}
                warning={E.warning(formatTime(issued.expiresAt))}
                expiresAt={Date.parse(issued.expiresAt)}
                filename="enroll-token.txt"
              />
            )}
            <div className={s.inlineRow}>
              <a href={agentDownloadUrl(env)} download>
                <Button icon={<Download size={14} aria-hidden />}>{E.downloadAgent}</Button>
              </a>
            </div>
            {isHttp && <Notice type="warning">{E.httpNote}</Notice>}
            <Notice type="info">{E.stepsNote}</Notice>
            <pre className={s.cmdBox}>
              {buildEnrollCommand(origin, issued.name, issued.address, issued.environment)}
            </pre>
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
