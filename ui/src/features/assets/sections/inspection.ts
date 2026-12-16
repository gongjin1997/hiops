import { useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { authKeys, type Me, type Navigation } from "@/lib/auth";
import { internalError } from "@/components/Notice/RequestError";
import { isApiError } from "@/lib/request/errors";
import { runInspection, type InspectReport } from "../api";
import L from "./inspection.json";

export const nodeLimit = 200;
export const masterLimit = 100;

export function canInspect(nav: Navigation | undefined, env: string) {
  return !!env && nav?.environmentId === env && ["node.agent:read", "node.inspect:execute"].every(
    key => nav.permissions?.includes(key) && nav.envPermissions?.includes(key),
  );
}

// 服务端计数由当次返回行累加，不能据此推断环境总数或后续节点的状态。
export function matchesReport(report: InspectReport, env: string) {
  if (report?.envId !== env || !Array.isArray(report.nodeFindings) || !Array.isArray(report.masterFindings) ||
      (report.inspectedAt !== undefined && (typeof report.inspectedAt !== "string" || !Number.isFinite(Date.parse(report.inspectedAt))))) return false;
  const { nodeFindings: nodes, masterFindings: masters } = report;
  return nodes.length === report.totalNodes && nodes.length <= nodeLimit &&
    nodes.every(n => typeof n?.nodeId === "string" && n.nodeId.trim() && typeof n.name === "string" &&
      typeof n.status === "string" && typeof n.address === "string") &&
    new Set(nodes.map(n => n.nodeId)).size === nodes.length &&
    nodes.filter(n => n.status === "online").length === report.onlineNodes &&
    masters.length === report.saltMasters && masters.length <= masterLimit &&
    masters.every(m => Number.isSafeInteger(m?.id) && typeof m.endpoint === "string" && typeof m.status === "string" &&
      typeof m.running === "string") && new Set(masters.map(m => m.id)).size === masters.length &&
    [report.saltBindings, report.managedFiles].every(count => Number.isSafeInteger(count) && count >= 0);
}

type Result = { report?: InspectReport; error?: string; pending?: boolean };

export function useInspection(env: string, actor: string, subject?: string) {
  const client = useQueryClient();
  const active = useRef<AbortController | null>(null);
  const [result, setResult] = useState<Result>({});
  useLayoutEffect(() => () => { active.current?.abort(); }, []);

  function allowed() {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    const me = client.getQueryState<Me>(authKeys.me);
    return nav?.status === "success" && nav.fetchStatus === "idle" && canInspect(nav.data, env) &&
      me?.status === "success" && me.data?.user.id === actor && me.data.user.subjectType === subject;
  }

  async function start() {
    if (!allowed() || active.current) return;
    const controller = new AbortController();
    active.current = controller;
    const current = () => !controller.signal.aborted && allowed();
    setResult({ pending: true });
    try {
      const report = await runInspection(env, controller.signal, current);
      if (current()) setResult(matchesReport(report, env) ? { report } : { error: L.invalid });
    } catch (error) {
      if (!current()) return;
      const denied = isApiError(error) && [401, 403, 404].includes(error.status);
      setResult({ error: denied ? L.denied : internalError(error)?.text ?? L.failed });
    } finally {
      if (active.current === controller) active.current = null;
    }
  }
  return { ...result, start, allowed };
}
