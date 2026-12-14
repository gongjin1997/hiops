import { useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { App, Button, Form, Input, Modal, type FormInstance } from "antd";
import { useQueryClient } from "@tanstack/react-query";
import { msg } from "@/i18n";
import { Notice } from "@/components/Notice/Notice";
import { internalError } from "@/components/Notice/RequestError";
import { useCloseGuard } from "@/components/Overlay/Forms";
import { StatusTag } from "@/components/Status/Status";
import { useNavigation } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { assetKeys, closeHostUse, registerHostUse, setHostLifecycle, type Host, type HostRequest } from "./api";
import M from "./hostMessages.json";
import s from "./hostForms.module.css";

const H = msg.assets.hosts;
const U = msg.assets.hostDetail.usage;
const hostFields = {
  hostName: M.nameError, address: H.form.invalidIp, lifecycleStatus: M.lifecycle, regionId: M.region,
  securityZoneId: M.zone, businessGroup: M.group, description: M.description,
};
type Kind = "create" | "lifecycle" | "retire" | "use" | "return" | "withdraw";

// 只认当前操作实际显示的控件。登记时 purpose 和兼容字段 reason 来自同一份输入。
function feedback(kind: Kind, error: unknown) {
  const fields = new Map<string, string>();
  let notice: ReactNode;
  if (isApiError(error) && error.status === 422) {
    const allowed: Record<string, string> = kind === "create" ? hostFields
      : kind === "use" ? { purpose: M.purpose }
      : kind === "withdraw" ? {}
      : { reason: kind === "retire" ? M.retire : kind === "return" ? M.returnError : M.reason };
    for (const { field, message } of error.fieldErrors) {
      const name = kind === "use" && field === "reason" ? "purpose" : field;
      if (Object.hasOwn(allowed, name)) {
        const fixed = (name === "hostName" && message === M.nameLength)
          || (kind === "return" && message === M.returnType);
        fields.set(name, fixed ? message : allowed[name]);
      } else if (field === "status" && (kind === "retire" || kind === "lifecycle")) {
        notice = M.status;
      } else {
        notice ??= M.hidden;
      }
    }
    if (!fields.size && !notice) notice = M.invalid;
  } else {
    const failure = internalError(error);
    if (failure) notice = failure.content ?? failure.text;
    else if (!isApiError(error)) notice = M.unknown;
    else if (error.status === 401 || error.status === 403) notice = M.denied;
    else if (error.status === 404) notice = M.missing;
    else if (error.status === 409) notice = kind === "create" ? M.duplicate
      : kind === "return" && error.message === M.returned ? M.returnConflict : M.conflict;
    else notice = error.status === 400 ? M.invalid : M.unknown;
  }
  return { fields: Array.from(fields, ([name, text]) => ({ name: [name], errors: [text] })), notice };
}

export function useHostWriteAccess(env: string) {
  const nav = useNavigation(env);
  return !nav.error && nav.data?.environmentId === env && nav.data.permissions?.includes("cmdb.asset:write") === true;
}

export function useHostWrite<V extends object>(env: string, form: FormInstance<V>, kind: Kind,
  write: (values: V) => Promise<string>, onClose: () => void, stale = false) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const id = useId();
  const active = useRef(false);
  const lock = useRef(false);
  const alert = useRef<HTMLSpanElement>(null);
  const [busy, setBusy] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [issue, setIssue] = useState<ReturnType<typeof feedback>>();
  const [readFailed, setReadFailed] = useState(false);

  useLayoutEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);

  useLayoutEffect(() => {
    if (!issue || busy) return;
    const frame = requestAnimationFrame(() => {
      const target = document.getElementById(id)?.querySelector<HTMLElement>(
        'input[aria-invalid="true"]:enabled, textarea[aria-invalid="true"]:enabled',
      ) ?? alert.current;
      target?.scrollIntoView?.({ block: "center" });
      target?.focus({ preventScroll: true });
    });
    return () => cancelAnimationFrame(frame);
  }, [id, issue, busy]);

  function clear(changed?: Partial<V>) {
    const entries = form.getFieldsError().filter(f => f.errors.length && (!changed || Object.hasOwn(changed, f.name[0])));
    if (entries.length) form.setFields(entries.map(({ name }) => ({ name, errors: [] as string[] })) as Parameters<typeof form.setFields>[0]);
    setIssue(undefined);
  }

  // hosts 是列表、单机和使用记录的共同前缀。一次失效覆盖所有正在显示的视图。
  async function refresh() {
    try {
      await client.invalidateQueries({ queryKey: assetKeys.hosts(env) }, { throwOnError: true });
      if (active.current) setReadFailed(false);
    } catch {
      if (active.current) setReadFailed(true);
    }
  }

  async function submit(values: V) {
    if (lock.current || !active.current || readFailed || stale) return;
    lock.current = true;
    setBusy(true);
    clear();
    try {
      const text = await write(values);
      if (!active.current) return;
      await refresh();
      if (active.current) {
        void message.success(text);
        onClose();
      }
    } catch (error) {
      if (!active.current) return;
      if (!isApiError(error) || error.status === 409 || error.status === 0 || error.status >= 500) await refresh();
      if (!active.current) return;
      const result = feedback(kind, error);
      form.setFields(result.fields as Parameters<typeof form.setFields>[0]);
      setIssue(result);
    } finally {
      lock.current = false;
      if (active.current) setBusy(false);
    }
  }

  const changed = stale && !busy && !readFailed;
  const error = (issue?.notice || readFailed || changed) && (
    <Notice type="error" action={readFailed && <Button size="small" onClick={() => void refresh()}>{M.load}</Button>}>
      <span ref={alert} className={s.feedback} tabIndex={-1}>
        {issue?.notice}{readFailed && <span> {M.readError}</span>}{changed && <span> {M.changed}</span>}
      </span>
    </Notice>
  );
  return {
    busy, dirty, error, readFailed,
    hasError: (name: string) => issue?.fields.some(field => field.name[0] === name),
    close: () => { if (active.current && !lock.current) onClose(); },
    formProps: {
      form, id, onFinish: submit, scrollToFirstError: { focus: true }, disabled: busy || readFailed,
      classNames: { helpItem: s.help, extra: s.hint },
      onValuesChange: (changed: Partial<V>) => { clear(changed); setDirty(true); },
    },
  };
}

export type HostAction =
  | { kind: "use" }
  | { kind: "lifecycle"; to: string }
  | { kind: "retire"; production?: string }
  | { kind: "return" | "withdraw"; record: HostRequest };

type Values = { purpose?: string; reason?: string; confirmName?: string };
interface Props {
  env: string; host: Host; action: HostAction; stale?: boolean; onClose: () => void;
}

export function HostActionModal({ env, host, action, stale, onClose }: Props) {
  const [form] = Form.useForm<Values>();
  const cancel = useRef<HTMLButtonElement>(null);
  const interacted = useRef(false);
  const { kind } = action;
  const retiring = kind === "retire";
  const using = kind === "use";
  const danger = retiring || kind === "return" || kind === "withdraw";
  const production = retiring && action.production;
  const typed = Form.useWatch("confirmName", form);
  const title = kind === "lifecycle" ? H.lifecycleTitle(host.hostName, msg.assets.lifecycle[action.to])
    : retiring ? H.retireTitle(host.hostName) : kind === "return" ? U.giveBackTitle(host.hostName)
    : (using ? U.registerTitle : M.withdraw) + msg.common.titleSep + host.hostName;
  const ok = using ? U.register : retiring ? H.retireOk : kind === "return" ? U.giveBack
    : kind === "withdraw" ? U.withdraw : H.lifecycleOk;
  const save = useHostWrite(env, form, kind, async (v: Values) => {
    const reason = v.reason?.trim() ?? "";
    if (action.kind === "use") {
      await registerHostUse(env, host.id, v.purpose?.trim() ?? "");
      return U.registered;
    }
    if (action.kind === "lifecycle" || action.kind === "retire") {
      await setHostLifecycle(env, host.id, action.kind === "retire" ? "retired" : action.to, reason);
      return H.lifecycleDone;
    }
    await closeHostUse(env, host.id, action.record, action.kind === "withdraw" ? U.giveBackReason : reason);
    return action.kind === "withdraw" ? M.withdrawn : U.returned;
  }, onClose, stale);
  const close = useCloseGuard(save.dirty && !danger, save.close);
  const blocked = stale || save.readFailed || (!!production && typed !== host.hostName);
  const required = kind !== "return";
  const reasonHint = using ? M.purpose : retiring ? M.retire : required ? M.reason : M.returnError;
  return (
    <Modal open width={460} title={production ? (
      <><StatusTag tone="error" icon={false}>{msg.common.productionTarget(production)}</StatusTag><div>{title}</div></>
    ) : title} keyboard={!save.busy} closable={!save.busy} mask={{ closable: !save.busy }}
      onCancel={() => void close()} afterOpenChange={open => {
        // 快速操作时，入场动画可能晚于字段反馈结束，不能再抢走错误焦点。
        if (open && danger && !interacted.current) cancel.current?.focus();
      }}
      footer={[
        <Button key="cancel" ref={cancel} disabled={save.busy} onClick={() => void close()}>{msg.common.cancel}</Button>,
        <Button key="save" type="primary" danger={danger} aria-label={ok} disabled={blocked} loading={save.busy}
          onClick={() => { interacted.current = true; form.submit(); }}>{ok}</Button>,
      ]}>
      {danger && <div className={s.context}>{retiring ? H.retireBody : kind === "return" ? U.giveBackBody : M.withdrawBody}</div>}
      <Form {...save.formProps} layout="vertical" disabled={save.busy || !!stale || save.readFailed}
        onChangeCapture={() => { interacted.current = true; }}
        onFinish={v => {
          interacted.current = true;
          if (!blocked && (!production || v.confirmName === host.hostName)) void save.formProps.onFinish(v);
        }}>
        {kind !== "withdraw" && (
          <Form.Item name={using ? "purpose" : "reason"} label={using ? U.purposeLabel : required ? H.reason : M.returnReason}
            required={required} rules={[{
              validator: (_, raw: string = "") => {
                const value = raw.trim();
                if (required && !value) return Promise.reject(new Error(using ? U.purposeRequired : H.reasonRequired));
                const bytes = new TextEncoder().encode(value).length;
                return bytes > 2400 || ((using || retiring) && bytes < 3) || value.includes("\0")
                  ? Promise.reject(new Error(reasonHint)) : Promise.resolve();
              },
            }]}>
            <Input.TextArea autoFocus={!danger} rows={3}
              placeholder={using ? U.purposePlaceholder : required ? H.reasonPlaceholder : M.returnHint} />
          </Form.Item>
        )}
        {production && <Form.Item name="confirmName" label={M.confirmName} required>
          <Input autoComplete="off" spellCheck={false} />
        </Form.Item>}
      </Form>
      {save.error}
    </Modal>
  );
}
