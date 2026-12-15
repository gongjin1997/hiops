// 系统环境抽屉（DESIGN.md 5.7、5.20、7.7）。目录由目标节点使用，页面只读写环境设置。
import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { useParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { App, Button, Form, Input, Select, Switch } from "antd";
import { msg } from "@/i18n";
import { FormDrawer } from "@/components/Overlay/Forms";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { Notice } from "@/components/Notice/Notice";
import { internalError } from "@/components/Notice/RequestError";
import { authKeys, useMe, useNavigation, type Navigation, type Me } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { api, enc, type RequestOptions } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { adminKeys, type SystemEnvironment, type SystemEnvironmentInput } from "../api";
import M from "../stageRootMessages.json";

const E = msg.admin.env,
  C = msg.admin.common;
const url = "/system/environments";
const defaultRoot = "/var/lib/hiops/stage";
const trim = (s: string) => s.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
const byteLength = (s: string) => new TextEncoder().encode(s).length;
const invalidText = (s: string) => s.includes("\0") || /\p{Cs}/u.test(s);
const normalized = (s: string) => trim(s).replace(/\/+$/u, "");
const validId = (id: unknown): id is string =>
  typeof id === "string" && !!trim(id) && id === trim(id) && id !== "." && id !== ".." && !invalidText(id);
const revision = (n: unknown): n is number => typeof n === "number" && Number.isSafeInteger(n) && n > 0;

function rootError(value: string) {
  // 与 systemEnvironmentInput.apply 同序。尾斜杠也占用 256 字节限额。
  const s = trim(value);
  if (!s) return;
  if (!s.startsWith("/")) return M.absolute;
  if (s.includes("..") || s.includes("\\") || invalidText(s)) return M.unsafe;
  if (byteLength(s) > 256) return M.length;
  if (!s.split("/").some((part) => part && part !== ".")) return M.root;
  // 去掉尾斜杠后露出的空白会被服务端再次裁去，可能使路径指向上级目录。
  if (/\p{White_Space}$/u.test(normalized(value))) return M.trailingSpace;
}

interface Props {
  open: boolean;
  editing: SystemEnvironment | null;
  onClose: () => void;
}
type Values = { name: string; class: string; description: string; localDeploymentParameters: boolean; stageRoot: string };
type Field = keyof Values;
const messages: Record<Field, string> = {
  name: M.name,
  class: M.class,
  description: M.description,
  stageRoot: M.absolute,
  localDeploymentParameters: M.localDeploymentParameters,
};
const fieldOrder: Field[] = ["name", "class", "description", "stageRoot", "localDeploymentParameters"];
function valuesOf(env: SystemEnvironment | null): Values {
  return {
    name: env?.name ?? "",
    class: env?.class || "custom",
    description: env?.description ?? "",
    localDeploymentParameters: env?.localDeploymentParameters ?? false,
    stageRoot: typeof env?.stageRoot === "string" ? env.stageRoot : "",
  };
}
function draft(values: Values, env: SystemEnvironment | null) {
  const payload: SystemEnvironmentInput = {};
  const old = valuesOf(env);
  const fields = {
    name: trim(values.name),
    class: values.class,
    description: trim(values.description),
    localDeploymentParameters: values.localDeploymentParameters,
  };
  for (const key of Object.keys(fields) as (keyof typeof fields)[]) {
    if (!env || (values[key] !== old[key] && fields[key] !== old[key])) Object.assign(payload, { [key]: fields[key] });
  }
  const root = normalized(values.stageRoot);
  if (root !== normalized(old.stageRoot)) payload.stageRoot = root;
  if (env) payload.revision = env.revision;
  return payload;
}

function permission(me?: Me, nav?: Navigation) {
  const write = "system.environment:write";
  if (!me?.user?.id || !Array.isArray(nav?.permissions) || !nav.permissions.includes(write)) return;
  if (
    nav.platformPermissions != null &&
    (!Array.isArray(nav.platformPermissions) || !nav.platformPermissions.includes(write))
  )
    return;
  return JSON.stringify([me.user.id, me.user.subjectType, nav.environmentId]);
}

// POST 和 PATCH 返回系统环境完整投影。不得把未返回的 stageRoot 当作默认目录。
function complete(row: SystemEnvironment | undefined): row is SystemEnvironment {
  if (!row || !validId(row.id) || !validId(row.appId) || !revision(row.revision)) return false;
  if (
    typeof row.name !== "string" ||
    !trim(row.name) ||
    typeof row.description !== "string" ||
    typeof row.role !== "string" ||
    typeof row.class !== "string" ||
    !Object.hasOwn(E.classes, row.class) ||
    typeof row.defaultTarget !== "string" ||
    !trim(row.defaultTarget)
  )
    return false;
  if (
    ![
      row.localDeploymentParameters,
      row.protected,
      row.maintenanceReadOnly,
      row.changeApprovalRequired,
      row.legacyDelivery,
      row.selected,
    ].every((v) => typeof v === "boolean")
  )
    return false;
  return (
    typeof row.stageRoot === "string" &&
    !!row.stageRoot &&
    !rootError(row.stageRoot) &&
    normalized(row.stageRoot) === row.stageRoot
  );
}
function matches(row: SystemEnvironment, previous: SystemEnvironment | null, body: SystemEnvironmentInput) {
  if (!complete(row)) return false;
  const root = body.stageRoot === undefined ? (previous ? previous.stageRoot : defaultRoot) : body.stageRoot || defaultRoot;
  return (
    (!previous || (row.id === previous.id && row.appId === previous.appId)) &&
    row.revision === (previous?.revision ?? 0) + 1 &&
    row.name === (body.name ?? previous?.name) &&
    row.class === (body.class ?? previous?.class) &&
    row.description === (body.description ?? previous?.description) &&
    row.localDeploymentParameters === (body.localDeploymentParameters ?? previous?.localDeploymentParameters) &&
    (root === undefined || row.stageRoot === root)
  );
}

export function EnvEditDrawer(props: Props) {
  return props.open ? <Session {...props} /> : null;
}

function Session({ editing, onClose }: Props) {
  const me = useMe(),
    nav = useNavigation(undefined);
  const { id } = useParams();
  const scope = permission(me.data, nav.data);
  const [opened] = useState({ scope, id: editing?.id });
  const changed =
    opened.id !== editing?.id ||
    opened.scope !== scope ||
    !!me.error ||
    !!nav.error ||
    (id !== undefined && id !== editing?.id);
  useEffect(() => {
    if (changed) onClose();
  }, [changed, onClose]);
  if (!scope || changed) return null;
  return (
    <ConfirmProvider>
      <Editor editing={editing} onClose={onClose} scope={scope} />
    </ConfirmProvider>
  );
}

type Problem = { notice?: ReactNode; fields?: Field[]; mode?: "locked" | "conflict" | "uncertain" };
function failure(e: unknown): Problem {
  const internal = internalError(e);
  if (internal) return { notice: internal.content ?? internal.text };
  if (!isApiError(e)) return { notice: M.uncertain, mode: "uncertain" };
  if (e.status === 401 || e.status === 403) return { notice: M.denied, mode: "locked" };
  if (e.status === 404) return { notice: M.missing, mode: "locked" };
  if (e.status === 409) return e.message === M.nameConflict ? { fields: ["name"] } : { notice: M.conflict, mode: "conflict" };
  if (e.status === 422) {
    const fields = fieldOrder.filter(
      (f) =>
        e.fieldErrors.some((issue) => issue.field === f) ||
        e.message === messages[f] ||
        (f === "stageRoot" && e.message === M.root),
    );
    const hidden = e.fieldErrors.some((x) => !Object.hasOwn(messages, x.field));
    return { fields, notice: hidden || !fields.length ? M.invalid : undefined };
  }
  return e.status === 400 ? { notice: M.invalid } : { notice: M.uncertain, mode: "uncertain" };
}

function Editor({ editing, onClose, scope }: { editing: SystemEnvironment | null; onClose: () => void; scope: string }) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const confirm = useConfirm();
  const [original, setOriginal] = useState(editing);
  const [form] = Form.useForm<Values>();
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<Problem>();
  const [receipt, setReceipt] = useState<{ id: string; appId: string }>();
  const [checked, setChecked] = useState<SystemEnvironment>();
  const mounted = useRef(false);
  const pending = useRef(false);
  const controller = useRef<AbortController | null>(null);
  const errorRef = useRef<HTMLDivElement>(null);
  const root = Form.useWatch("stageRoot", form) ?? valuesOf(original).stageRoot;
  const missing = !!original && original.stageRoot === undefined;
  const reset = !!original?.stageRoot && !trim(root);
  const malformed =
    !!original &&
    (!validId(original.id) ||
      !revision(original.revision) ||
      (original.stageRoot !== undefined &&
        (typeof original.stageRoot !== "string" || !original.stageRoot || !!rootError(original.stageRoot))));
  const locked = malformed || !!problem?.mode;
  const target = original?.id ?? receipt?.id;
  const latestRevision = useRef(editing?.revision);
  useLayoutEffect(() => {
    latestRevision.current = editing?.revision;
  }, [editing?.revision]);
  const confirmation = useRef<Element | null>(null);
  const focusRequested = useRef(false);
  useLayoutEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      controller.current?.abort();
    };
  }, []);
  function active() {
    const actor = client.getQueryState<Me>(authKeys.me);
    const nav = client.getQueryState<Navigation>(authKeys.navigation(""));
    return mounted.current && !actor?.error && !nav?.error && permission(actor?.data, nav?.data) === scope;
  }
  useLayoutEffect(() => {
    if (!problem || busy || !focusRequested.current) return;
    let frame = 0;
    function focusError() {
      if (!focusRequested.current) return;
      if (confirmation.current?.getClientRects().length) {
        frame = requestAnimationFrame(focusError);
        return;
      }
      confirmation.current = null;
      focusRequested.current = false;
      if (problem?.fields?.length) form.scrollToField(problem.fields[0], { focus: true, block: "center" });
      else errorRef.current?.focus();
    }
    frame = requestAnimationFrame(focusError);
    return () => cancelAnimationFrame(frame);
  }, [problem, busy, form]);

  function report(next: Problem, e?: unknown) {
    if (next.fields?.length)
      form.setFields(
        next.fields.map((name) => ({
          name,
          errors: [
            isApiError(e) && e.status === 409
              ? M.nameConflict
              : name === "stageRoot" && isApiError(e) && e.message === M.root
                ? M.root
                : messages[name],
          ],
        })),
      );
    focusRequested.current = true;
    setProblem(next);
  }
  function start() {
    pending.current = true;
    setBusy(true);
    setChecked(undefined);
    controller.current = new AbortController();
    return controller.current.signal;
  }
  function finish() {
    pending.current = false;
    controller.current = null;
    if (mounted.current) setBusy(false);
  }
  const read = (id: string, signal: AbortSignal) =>
    api.get<SystemEnvironment>(url + "/" + enc(id), { signal, expectedStatus: 200, skipAuthRedirect: true });
  async function inspect() {
    if (!target || pending.current || !active()) return;
    const conflict = problem?.mode === "conflict";
    const signal = start();
    try {
      const latest = await read(target, signal);
      if (!active()) return;
      if (!complete(latest) || latest.id !== target || (original?.appId ?? receipt?.appId) !== latest.appId) {
        report({
          mode: conflict ? "conflict" : "uncertain",
          notice: latest?.stageRoot === undefined ? M.oldResponse : M.uncertain,
        });
        return;
      }
      if (conflict) {
        const ok = await confirm({ title: M.reload, content: M.reloadBody, warning: true, okText: M.reload });
        if (!ok || !active()) return;
        form.setFieldsValue(valuesOf(latest));
        setOriginal(latest);
        setDirty(false);
        setProblem(undefined);
      } else setChecked(latest);
    } catch (error) {
      if (!active()) return;
      const failed = failure(error);
      report(
        failed.mode === "locked"
          ? failed
          : { mode: conflict ? "conflict" : "uncertain", notice: internalError(error)?.content ?? M.readFailed },
      );
    } finally {
      finish();
    }
  }

  async function save(values: Values) {
    if (!active() || pending.current || locked) return;
    const body = draft(values, original);
    if (original && Object.keys(body).length === 1) {
      report({ notice: M.unchanged });
      return;
    }
    if (original && (latestRevision.current ?? 0) > original.revision) {
      report({ notice: M.conflict, mode: "conflict" });
      return;
    }
    const signal = start();
    setProblem(undefined);
    let reading = false;
    try {
      if (original && body.stageRoot === "") {
        const ok = await confirm({
          title: (
            <span
              ref={(el) => {
                if (el) confirmation.current = el.closest('[role="dialog"]');
              }}
            >
              {M.confirmReset}
            </span>
          ),
          content: (
            <>
              {M.resetBody} <code>{defaultRoot}</code>
            </>
          ),
          okText: M.confirm,
          warning: true,
        });
        if (!ok || !active()) return;
      }
      if (original && (latestRevision.current ?? 0) > original.revision) {
        report({ notice: M.conflict, mode: "conflict" });
        return;
      }
      const options: RequestOptions = { expectedStatus: original ? 200 : 201, signal, skipAuthRedirect: true };
      const result = original
        ? await api.patch<SystemEnvironment>(url + "/" + enc(original.id), body, options)
        : await api.post<SystemEnvironment>(url, body, options);
      if (!active()) return;
      if (!result || !validId(result.id) || (original && original.id !== result.id)) {
        report({ notice: M.uncertain, mode: "uncertain" });
        return;
      }
      if (!matches(result, original, body)) {
        report({ notice: result.stageRoot === undefined ? M.oldResponse : M.uncertain, mode: "uncertain" });
        return;
      }
      setReceipt({ id: result.id, appId: result.appId });
      reading = true;
      const latest = await read(result.id, signal);
      if (!active()) return;
      if (
        !matches(latest, original, body) ||
        (latestRevision.current ?? 0) > result.revision ||
        latest.appId !== result.appId ||
        latest.id !== result.id ||
        latest.stageRoot !== result.stageRoot
      ) {
        report({ notice: latest?.stageRoot === undefined ? M.oldResponse : M.uncertain, mode: "uncertain" });
        return;
      }
      client.setQueryData(adminKeys.env(result.id), latest);
      void client.invalidateQueries({ queryKey: adminKeys.envs, exact: true });
      void client.invalidateQueries({ queryKey: envKeys.list, exact: true });
      void message.success(original ? E.updated : E.created);
      onClose();
    } catch (error) {
      if (!active()) return;
      const failed = failure(error);
      if (reading && failed.mode !== "locked")
        report({ notice: internalError(error)?.content ?? M.readFailed, mode: "uncertain" });
      else report(failed, error);
    } finally {
      finish();
    }
  }
  const enter = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing) return;
    e.preventDefault();
    if (!e.repeat && !pending.current && !locked) form.submit();
  };
  const hint = malformed ? M.uncertain : problem?.notice;
  const canCheck = validId(target) && (problem?.mode === "uncertain" || problem?.mode === "conflict");
  return (
    <FormDrawer
      open
      size={720}
      title={original ? E.editTitle(original.name) : E.create}
      dirty={dirty}
      readOnly={locked}
      submitting={busy}
      onClose={() => {
        if (!pending.current && active()) onClose();
      }}
      onSubmit={() => form.submit()}
      submitText={original ? C.save : C.create}
      cancelText={locked ? C.close : C.cancel}
      extraFooter={
        canCheck ? (
          <Button onClick={inspect} disabled={busy}>
            {problem?.mode === "conflict" ? M.reload : M.inspect}
          </Button>
        ) : undefined
      }
      error={
        hint && (
          <div ref={errorRef} tabIndex={-1}>
            {hint}
          </div>
        )
      }
    >
      <Form
        form={form}
        layout="vertical"
        initialValues={valuesOf(original)}
        disabled={busy || locked}
        style={{ maxWidth: "calc(var(--hi-space-48) * 13 + var(--hi-space-16))" }}
        validateTrigger="onBlur"
        scrollToFirstError={{ focus: true, block: "center" }}
        onFinish={save}
        onValuesChange={(changed: Partial<Values>) => {
          focusRequested.current = false;
          setDirty(true);
          const fields = fieldOrder.filter((key) => Object.hasOwn(changed, key) && form.getFieldError(key).length);
          if (fields.length) form.setFields(fields.map((name) => ({ name, errors: [] })));
          setProblem((prev) =>
            prev?.fields ? { fields: prev.fields.filter((f) => !Object.hasOwn(changed, f)) } : undefined,
          );
        }}
      >
        <Form.Item
          name="name"
          label={E.form.name}
          rules={[{ required: true, whitespace: true, message: E.form.nameRequired }]}
        >
          <Input placeholder={E.form.namePlaceholder} maxLength={64} autoFocus onPressEnter={enter} />
        </Form.Item>
        <Form.Item name="class" label={E.form.class} extra={E.form.classHelp}>
          <Select options={Object.entries(E.classes).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        <Form.Item name="description" label={E.form.description}>
          <Input.TextArea rows={3} placeholder={E.form.descriptionPlaceholder} maxLength={500} />
        </Form.Item>
        <Form.Item
          name="stageRoot"
          label={M.label}
          rules={[
            {
              validator: (_, v: string) => {
                const error = rootError(v ?? "");
                return error ? Promise.reject(new Error(error)) : Promise.resolve();
              },
            },
          ]}
          extra={
            <>
              <div>{M.usage}</div>
              <div>
                {M.default} <code>{defaultRoot}</code>
              </div>
              <div>{missing ? M.legacy : original ? M.preserve : M.empty}</div>
            </>
          }
        >
          <Input
            className="hi-mono"
            allowClear
            spellCheck={false}
            autoComplete="off"
            placeholder={missing ? M.unknown : defaultRoot}
            onPressEnter={enter}
          />
        </Form.Item>
        {reset && (
          <div style={{ marginBottom: "var(--hi-space-16)" }}>
            <Notice type="warning">
              {M.reset} <code>{defaultRoot}</code>
            </Notice>
          </div>
        )}
        <Form.Item
          name="localDeploymentParameters"
          label={E.form.localParams}
          valuePropName="checked"
          extra={E.form.localParamsHelp}
        >
          <Switch />
        </Form.Item>
        {checked && (
          <Notice type="info">
            {M.checked} <code>{checked.stageRoot}</code> · {M.version} {checked.revision}
          </Notice>
        )}
      </Form>
    </FormDrawer>
  );
}
