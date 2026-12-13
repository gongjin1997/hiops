import { useRef, useState, type ReactNode } from "react";
import { Checkbox, Form, Input, Switch } from "antd";
import { CopyText, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, useUnsavedGuard } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { notify as N } from "../integrationMessages.json";
import {
  channelBody, createSaveIntent, draftErrors, errorNumber, notifications,
  type Channel, type ChannelList, type Draft, type Purpose,
} from "../notifications";
import type { NotificationModel } from "../useNotificationChannels";
import s from "../admin.module.css";

const C = msg.admin.common;
export const purposeText = (purposes: Purpose[]) => purposes.map((p) => N[p]).join(msg.common.listSep) || msg.common.empty;

export function ChannelDetails({ item }: { item: Channel }) {
  const test = item.lastTest;
  return <Descriptions columns={2} items={[
    { label: N.name, value: item.name },
    { label: N.kind, value: N.webhook },
    { label: N.purposes, value: purposeText(item.purposes) },
    { label: C.enabled, value: item.enabled ? C.yes : C.no },
    { label: N.host, value: item.urlHost || (item.hasUrl ? C.configured : C.unconfigured) },
    { label: N.secret, value: item.hasSigningSecret ? C.configured : C.unconfigured },
    { label: C.updatedAt, value: <Time value={item.updatedAt} /> },
    { label: C.lastTestedAt, value: <Time value={test?.finishedAt ?? test?.createdAt} /> },
    !!test && { label: C.lastTestMessage, value: test.status === "succeeded" ? N.received : test.status === "failed" ? N.failedHint : N.unknown },
    !!test?.requestId && { label: N.requestId, value: <CopyText value={test.requestId} /> },
  ]} />;
}

interface Props {
  original?: Channel;
  model: NotificationModel;
  list: ChannelList;
  onClose: () => void;
  onSaved: (item: Channel, confirmed: boolean) => void;
}

const fields: Record<keyof Draft, string> = {
  name: N.nameInvalid, purposes: N.purposeRequired, url: N.addressInvalid, enabled: N.invalid,
  signingSecret: N.secretInvalid, clearSigningSecret: N.secretInvalid,
};

export function NotificationDrawer({ original, list, model, onClose, onSaved }: Props) {
  const [form] = Form.useForm<Draft>();
  const confirm = useConfirm();
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ReactNode>();
  const [conflict, setConflict] = useState<Channel | "failed" | "removed">();
  const lock = useRef(false);
  const [intent] = useState(createSaveIntent);
  useUnsavedGuard(dirty);
  const enabled = Form.useWatch("enabled", form) ?? original?.enabled ?? true;
  const address = Form.useWatch("url", form)?.trim();
  const clear = Form.useWatch("clearSigningSecret", form);
  const source = typeof conflict === "object" ? conflict : original;
  const disabling = source?.enabled && !enabled;
  const initial: Draft = { enabled: original?.enabled ?? true, name: original?.name ?? "", purposes: original?.purposes ?? list.purposes };

  const reread = async () => {
    const latest = await model.refresh();
    setConflict(latest ? latest.items.find((c) => c.id === original?.id) ?? "removed" : "failed");
  };

  const showFields = (problems: Partial<Record<keyof Draft, string>>) => {
    const names = Object.keys(problems) as (keyof Draft)[];
    if (!names.length) return false;
    form.setFields(names.map((name) => ({ name, errors: [problems[name]!] })));
    window.requestAnimationFrame(() => form.scrollToField(names[0], { focus: true, block: "center" }));
    return true;
  };

  const submit = async (draft: Draft) => {
    if (lock.current || !model.write) return;
    setError(undefined);
    if (showFields(draftErrors(draft, list, source))) return;
    lock.current = true;
    setBusy(true);
    try {
      if (conflict === "failed") return await reread();
      if (conflict === "removed") return;
      const body = channelBody(draft, list, source);
      if (conflict && !(await confirm({
        title: N.compare, danger: true, okText: N.overwrite, width: 720,
        content: <div className={s.formCard}>
          <Descriptions columns={2} items={[
            { label: N.latest, value: <b>{conflict.name}</b> },
            { label: N.draft, value: <b>{body.name}</b> },
            { label: N.purposes, value: conflict.enabled ? purposeText(conflict.purposes) : C.disabled },
            { label: N.purposes, value: enabled ? purposeText(body.purposes) : C.disabled },
            { label: N.host, value: conflict.urlHost || C.unconfigured },
            { label: N.address, value: body.url ? N.replacement : N.retained },
            { label: N.secret, value: conflict.hasSigningSecret ? C.configured : C.unconfigured },
            { label: N.secret, value: body.clearSigningSecret ? N.clear : body.signingSecret ? N.replacement : N.retained },
          ]} />
          <Notice type="warning">{N.overwriteHint}</Notice>
        </div>,
      }))) return;
      if (disabling && !(await confirm({
        title: N.disable + msg.common.titleSep + source.name,
        content: N.disabledHint, okText: msg.common.disable, danger: true,
      }))) return;
      if (body.clearSigningSecret && !(await confirm({
        title: N.clear, content: N.clearConfirm, okText: msg.common.clear, danger: true,
      }))) return;
      const saved = await notifications.save(source?.id, body, intent(body));
      if (!saved?.id || !saved.revision) throw new Error(N.saveError);
      form.resetFields();
      setDirty(false);
      const latest = await model.refresh();
      onSaved(saved, !!latest?.items.some((c) => c.id === saved.id && c.revision === saved.revision));
    } catch (e) {
      if (isApiError(e)) {
        if (e.status === 403) return await model.revoke();
        const problems: Partial<Record<keyof Draft, string>> = {};
        for (const f of e.fieldErrors) {
          if (!Object.hasOwn(fields, f.field) || (!enabled && f.field !== "name") || disabling) continue;
          const key = f.field as keyof Draft;
          problems[key] = key === "name" && (/duplicate/i.test(f.message) || f.message.includes(N.duplicateMarker) || f.message.includes(N.existsMarker)) ? N.duplicate : fields[key];
        }
        if (showFields(problems)) return;
        if (e.status === 409 && original) return await reread();
        if (e.status === 409) {
          showFields({ name: N.duplicate });
          return;
        }
      }
      const number = errorNumber(e);
      setError(<>{N.saveError} {number && <CopyText value={number} />}</>);
    } finally {
      lock.current = false;
      setBusy(false);
    }
  };

  const changed = !!address && source?.hasSigningSecret;
  const validate = (name: keyof Draft) => ({
    validator: async () => {
      const problem = draftErrors(form.getFieldsValue(), list, source)[name];
      if (problem) throw new Error(problem);
    },
  });
  return (
    <FormDrawer open title={original ? N.edit + msg.common.titleSep + original.name : N.add}
      dirty={dirty} submitting={busy} error={error} onClose={() => { if (!lock.current) onClose(); }}
      submitText={conflict === "failed" ? N.retry : conflict ? N.compare : disabling ? msg.common.disable : C.save}
      readOnly={conflict === "removed"} danger={!!disabling} onSubmit={() => form.submit()}>
      <Form form={form} layout="vertical" className={s.formNarrow} initialValues={initial}
        disabled={busy} autoComplete="off" scrollToFirstError={{ focus: true }} onFinish={submit}
        onValuesChange={(values) => {
          setDirty(true);
          setError(undefined);
          if ("url" in values) form.setFields([{ name: "signingSecret", errors: [] }]);
          if ("enabled" in values) form.setFields([{ name: "name", errors: [] }]);
        }}>
        {conflict && <Form.Item>
          <Notice type="warning">{conflict === "removed" ? N.removed : conflict === "failed" ? N.unavailable : N.conflict}</Notice>
        </Form.Item>}
        <Form.Item><b>{N.webhook}</b></Form.Item>
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked"><Switch /></Form.Item>
        <Form.Item name="name" label={N.name} required rules={[validate("name")]} validateTrigger="onBlur">
          <Input autoFocus disabled={busy || !!disabling} placeholder={N.nameHint} onPressEnter={(e) => { e.preventDefault(); form.submit(); }} />
        </Form.Item>
        {enabled ? <>
          <Form.Item name="purposes" label={N.purposes} required>
            <Checkbox.Group options={list.purposes.map((value) => ({ value, label: N[value] }))} />
          </Form.Item>
          <Form.Item name="url" label={N.address} required={!source?.hasUrl} validateTrigger="onBlur" rules={[validate("url")]}
            extra={source?.hasUrl ? [source.urlHost, N.keepAddress].join(msg.common.titleSep) : N.addressHint}>
            <Input type="password" autoComplete="off" disabled={busy || clear} onPressEnter={(e) => { e.preventDefault(); form.submit(); }} />
          </Form.Item>
          <Form.Item name="signingSecret" label={N.secret} required={!!changed} dependencies={["url"]}
            extra={source?.hasSigningSecret ? changed ? N.secretRequired : C.secretHint : N.secretHint}>
            <Input type="password" autoComplete="new-password" disabled={busy || clear} onPressEnter={(e) => { e.preventDefault(); form.submit(); }} />
          </Form.Item>
          {source?.hasSigningSecret && !address && (
            <Form.Item name="clearSigningSecret" valuePropName="checked">
              <Checkbox onChange={() => form.setFieldValue("signingSecret", "")}>{N.clear}</Checkbox>
            </Form.Item>
          )}
        </> : <Notice type="warning">{disabling ? N.disabledHint : N.disabledNew}</Notice>}
      </Form>
    </FormDrawer>
  );
}
