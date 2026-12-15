import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { Checkbox, Form, Input, Select, Switch } from "antd";
import { CopyText, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, useUnsavedGuard } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import F from "../notificationMessages.json";
import { notify as N } from "../integrationMessages.json";
import {
  availableKinds, channelBody, createSaveIntent, draftErrors, errorNumber, notifications, robotHosts, testSummary,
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
    { label: N.kind, value: F.kinds[item.kind] },
    { label: N.purposes, value: purposeText(item.purposes) },
    { label: C.enabled, value: item.enabled ? C.yes : C.no },
    { label: N.host, value: item.urlHost || (item.hasUrl ? C.configured : C.unconfigured) },
    item.kind !== "wecom" && { label: N.secret, value: item.hasSigningSecret ? C.configured : C.unconfigured },
    { label: C.updatedAt, value: <Time value={item.updatedAt} /> },
    { label: C.lastTestedAt, value: <Time value={test?.finishedAt ?? test?.createdAt} /> },
    !!test && { label: C.lastTestMessage, value: testSummary(item, test) },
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
  kind: F.choose, name: N.nameInvalid, purposes: N.purposeRequired, url: N.addressInvalid, enabled: N.invalid,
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
  const active = useRef(false);
  useLayoutEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);
  const [intent] = useState(createSaveIntent);
  useUnsavedGuard(dirty);
  const enabled = Form.useWatch("enabled", form) ?? original?.enabled ?? true;
  const address = Form.useWatch("url", form)?.trim();
  const clear = Form.useWatch("clearSigningSecret", form);
  const source = typeof conflict === "object" ? conflict : original;
  const disabling = source?.enabled && !enabled;
  const kinds = availableKinds(list);
  const [initialKind] = useState(original?.kind ?? kinds[0]);
  const kind = Form.useWatch("kind", { form, preserve: true }) ?? initialKind;
  const signed = kind !== "wecom";
  const host = kind === "webhook" ? undefined : robotHosts[kind];
  const [switched, setSwitched] = useState(false);
  const [invalid, setInvalid] = useState<string[]>([]);
  const unavailable = !kinds.includes(kind) || (!!source && source.kind !== kind);
  const initial: Draft = {
    kind: initialKind, enabled: original?.enabled ?? true,
    name: original?.name ?? "", purposes: original?.purposes ?? list.purposes,
  };

  const reread = async () => {
    const latest = await model.refresh();
    if (!active.current) return;
    setConflict(latest ? latest.items.find((c) => c.id === original?.id) ?? "removed" : "failed");
  };

  const showFields = (problems: Partial<Record<keyof Draft, string>>) => {
    const names = Object.keys(problems) as (keyof Draft)[];
    if (!names.length) return false;
    setInvalid(names);
    form.setFields(names.map((name) => ({ name, errors: [problems[name]!] })));
    window.requestAnimationFrame(() => { if (active.current) form.scrollToField(names[0], { focus: true, block: "center" }); });
    return true;
  };

  const submit = async (values: Draft) => {
    const draft = { ...values, kind };
    if (!active.current || lock.current || !model.write || unavailable) return;
    setError(undefined);
    // 无本地规则的控件不会在重提时自动清除上一轮服务端错误。
    const previous = (Object.keys(fields) as (keyof Draft)[]).filter(name => form.getFieldError(name).length);
    if (previous.length) form.setFields(previous.map(name => ({ name, errors: [] })));
    setInvalid([]);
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
            signed && { label: N.secret, value: conflict.hasSigningSecret ? C.configured : C.unconfigured },
            signed && { label: N.secret, value: body.clearSigningSecret ? N.clear : body.signingSecret ? N.replacement : N.retained },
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
      if (!active.current) return;
      const saved = await notifications.save(source?.id, body, intent(body));
      if (!active.current) return;
      if (!saved?.id || !saved.revision || saved.kind !== kind || (source && saved.id !== source.id)) throw new Error(N.saveError);
      form.resetFields();
      setDirty(false);
      const latest = await model.refresh();
      if (active.current) onSaved(saved, !!latest?.items.some((c) => c.id === saved.id && c.kind === saved.kind && c.revision === saved.revision));
    } catch (e) {
      if (!active.current) return;
      if (isApiError(e)) {
        if (e.status === 403) return await model.revoke();
        const problems: Partial<Record<keyof Draft, string>> = {};
        for (const f of e.fieldErrors) {
          if (!Object.hasOwn(fields, f.field) || (!enabled && f.field !== "name") || disabling) continue;
          const key = f.field as keyof Draft;
          if ((!signed && (key === "signingSecret" || key === "clearSigningSecret")) || (key === "kind" && (original || kinds.length === 1))) continue;
          if (key === "name" && (/duplicate/i.test(f.message) || f.message.includes(N.duplicateMarker) || f.message.includes(N.existsMarker))) {
            problems.name = N.duplicate;
          } else if (key === "url" && host && f.message.includes(F.policyMarker)) {
            problems.url = F.policy + " " + host;
          } else problems[key] = fields[key];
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
      if (active.current) setBusy(false);
    }
  };

  const changed = !!address && source?.hasSigningSecret;
  const validate = (name: keyof Draft) => ({
    validator: async () => {
      const problem = draftErrors({ ...form.getFieldsValue(), kind }, list, source)[name];
      if (problem) throw new Error(problem);
    },
  });
  return (
    <FormDrawer open title={original ? N.edit + msg.common.titleSep + original.name : N.add}
      dirty={dirty} submitting={busy} error={error} onClose={() => { if (!lock.current) onClose(); }}
      submitText={conflict === "failed" ? N.retry : conflict ? N.compare : disabling ? msg.common.disable : C.save}
      readOnly={unavailable || conflict === "removed"} danger={!!disabling} onSubmit={() => form.submit()}>
      <Form form={form} layout="vertical" className={s.formNarrow} initialValues={initial}
        disabled={busy || unavailable} autoComplete="off" scrollToFirstError={{ focus: true }} onFinish={submit}
        onFieldsChange={(_, all) => setInvalid(all.filter(f => f.errors?.length).map(f => String(f.name[0])))}
        onValuesChange={(values) => {
          setDirty(true);
          setError(undefined);
          if ("kind" in values) {
            setSwitched(!!(form.getFieldValue("url") || form.getFieldValue("signingSecret")));
            form.resetFields(["url", "signingSecret", "clearSigningSecret"]);
          }
          if ("url" in values) setSwitched(false);
          if ("url" in values || "signingSecret" in values) form.setFields([{ name: "signingSecret", errors: [] }]);
          if ("purposes" in values) form.setFields([{ name: "purposes", errors: [] }]);
          if ("enabled" in values) {
            form.setFields([{ name: "name", errors: [] }]);
          }
        }}>
        {conflict && <Form.Item>
          <Notice type="warning">{conflict === "removed" ? N.removed : conflict === "failed" ? N.unavailable : N.conflict}</Notice>
        </Form.Item>}
        {unavailable && <Form.Item><Notice type="warning">{F.unavailable}</Notice></Form.Item>}
        {!original && kinds.length > 1 ? (
          <Form.Item name="kind" label={N.kind} required extra={F.hint[kind]}>
            <Select options={kinds.map(value => ({ value, label: F.kinds[value] }))} />
          </Form.Item>
        ) : (
          <Form.Item label={N.kind} required extra={F.hint[kind]}><b>{F.kinds[kind]}</b></Form.Item>
        )}
        {enabled && switched && <Form.Item><Notice>{signed ? F.switched : F.wecomSwitched}</Notice></Form.Item>}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked"><Switch /></Form.Item>
        <Form.Item name="name" label={N.name} required rules={[validate("name")]} validateTrigger="onBlur">
          <Input autoFocus disabled={busy || unavailable || !!disabling} placeholder={N.nameHint} onPressEnter={(e) => { e.preventDefault(); form.submit(); }} />
        </Form.Item>
        {enabled ? <>
          <Form.Item name="purposes" label={N.purposes} required>
            <Checkbox.Group options={list.purposes.map((value) => ({ value, label: N[value] }))} />
          </Form.Item>
          <Form.Item name="url" label={N.address} required={!source?.hasUrl} validateTrigger="onBlur" rules={[validate("url")]}
            extra={invalid.includes("url") ? undefined : source?.hasUrl ? [source.urlHost, N.keepAddress].join(msg.common.titleSep) : host ? F.domain + " " + host : N.addressHint}>
            <Input type="password" autoComplete="off" disabled={busy || unavailable || clear} onPressEnter={(e) => { e.preventDefault(); form.submit(); }} />
          </Form.Item>
          {signed && <Form.Item name="signingSecret" label={N.secret} required={!!changed} dependencies={["url"]}
            extra={invalid.includes("signingSecret") ? undefined : source?.hasSigningSecret ? changed ? N.secretRequired : C.secretHint : kind === "webhook" ? N.secretHint : F.signing[kind]}>
            <Input type="password" autoComplete="new-password" disabled={busy || unavailable || clear} onPressEnter={(e) => { e.preventDefault(); form.submit(); }} />
          </Form.Item>}
          {signed && source?.hasSigningSecret && !address && (
            <Form.Item name="clearSigningSecret" valuePropName="checked">
              <Checkbox onChange={() => form.setFieldValue("signingSecret", "")}>{N.clear}</Checkbox>
            </Form.Item>
          )}
        </> : <Notice type="warning">{disabling ? N.disabledHint : N.disabledNew}</Notice>}
      </Form>
    </FormDrawer>
  );
}
