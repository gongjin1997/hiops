import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router";
import { App, Input } from "antd";
import { msg } from "@/i18n";
import { Sub, VStack } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { useUnsavedGuard } from "@/components/Overlay/Forms";
import { envHref, productionConfirmMeta, useCurrentEnvironment } from "@/lib/env";
import { enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { AccountSelect, verifyAccount, type Choice } from "../JobAccount";
import type { OpsScript } from "../api";
import { parameters, type Declaration, type Problem } from "./model";
import { authorized, failure, submit, type Intent, type Scope } from "./request";

const M = msg.ops.commands;
const T = msg.ops.accountChoice;

export function useCommand(scope: Scope, script: OpsScript | undefined, rules: Declaration,
  name: string, hosts: string[], timeout: number) {
  const { env } = scope;
  const { env: environment } = useCurrentEnvironment();
  const prod = productionConfirmMeta(environment, env);
  const { message } = App.useApp();
  const client = useQueryClient();
  const navigate = useNavigate();
  const confirm = useConfirm();
  const [values, setValues] = useState(new Map<string, string>());
  const [problem, setProblem] = useState<Problem>({});
  const [choice, setChoice] = useState<Choice>();
  const [invalid, setInvalid] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [accepted, setAccepted] = useState("");
  const active = useRef<AbortController | null>(null);
  const intent = useRef<Intent | null>(null);
  const bound = script?.executeUser?.trim();
  const username = bound || choice?.id;
  useEffect(() => {
    if (bound) { setChoice(undefined); setInvalid(undefined); }
  }, [bound]);
  const params = parameters(rules.fields, values);
  const blocked = !!(busy || accepted || invalid || problem.reload || rules.error || !params);

  useLayoutEffect(() => () => {
    active.current?.abort();
    intent.current = null;
  }, []);
  useUnsavedGuard(!accepted && !!(name || script || hosts.length || choice || timeout !== 300));
  useEffect(() => {
    if (accepted) navigate(envHref(env, "ops/runs/" + enc(accepted)));
  }, [env, accepted, navigate]);

  async function start() {
    if (active.current || blocked || !params) return;
    if (!script) return void message.error(M.needScript);
    if (!hosts.length) return void message.error(M.needHosts);
    const controller = new AbortController();
    active.current = controller;
    const { signal } = controller;
    const current = () => !signal.aborted && authorized(client, scope, script);
    let sent = false;
    setBusy(true);
    try {
      if (!current()) return;
      if (prod.isProd && !await confirm({
        title: M.prodConfirmTitle(script.scriptName), content: M.prodConfirmBody, okText: M.submit, ...prod.confirmProps,
      })) return;
      if (!current()) return;
      if (!bound && choice) await verifyAccount(env, choice.id, signal);
      if (!current()) return;
      sent = true;
      setProblem({});
      const id = await submit(env, {
        name: name.trim() || undefined, hosts, scriptName: script.scriptName, scriptDigest: script.sha256,
        scriptType: script.type || "shell", executeUser: username, timeout, confirmEnvironment: prod.confirmEnvironment,
      }, script.id, params, intent, signal);
      if (!current()) return;
      setAccepted(id);
      void message.success(M.submitted);
    } catch (e) {
      if (!current()) return;
      if (!sent) {
        if (isApiError(e) && [403, 404, 422].includes(e.status)) setInvalid(e.status === 403 ? T.denied : T.invalid);
        else void message.error(T.failed);
        return;
      }
      if (!bound && choice && isApiError(e) && e.fieldErrors.some(f => f.field === "executeUser")) setInvalid(T.invalid);
      const error = failure(e, Object.keys(params));
      if (error.reload) { setValues(new Map()); intent.current = null; }
      setProblem(error);
    } finally {
      if (!signal.aborted) {
        active.current = null;
        setBusy(false);
      }
    }
  }

  const field = bound ? <VStack gap={4}>
    <Input aria-label={M.account} value={bound} readOnly />
    <Sub>{T.bound}</Sub>
  </VStack> : <AccountSelect env={env} value={choice} busy={busy} invalid={invalid} onInvalid={setInvalid}
    onChange={item => { setChoice(item); setInvalid(undefined); }} />;
  return { start, busy, blocked, username, field, values, problem, change: (key: string, text: string) => {
    setProblem({});
    setValues(old => new Map(old).set(key, text));
  } };
}
