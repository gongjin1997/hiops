import { useLayoutEffect, useRef } from "react";
import type { CandidateListResponse } from "@/api/schema";
import { msg } from "@/i18n";
import { candidates as T } from "@/i18n/zh-CN/features/candidates";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";
import { ApiError, isApiError } from "@/lib/request/errors";

const paths = { application: "/applications", environment: "/deployment-targets" };
export type CandidateField = keyof typeof paths;
export type Selection = { env: string; id: string; name: string };

// 不是环境成员时，接口也可能用 404 隐藏该环境。
export function accessError(error: unknown) {
  if (!isApiError(error)) return;
  if (error.status === 403) return T.forbidden;
  if (error.status === 404) return msg.shell.states.envGoneTitle;
}

export function readCandidates(env: string, field: CandidateField, q: string, cursor: string, signal: AbortSignal) {
  return api.get<CandidateListResponse>(envApi(env, paths[field]), { query: { q, limit: 20, cursor }, signal });
}

// q 是模糊匹配，不能用第一条代替选中的标识。确认期间也可能发生归档或删除。
async function verify(env: string, field: CandidateField, selected: Selection, signal: AbortSignal) {
  const invalid = (message: string) => new ApiError(422, message, "VALIDATION_FAILED", { field });
  if (!selected?.id || selected.env !== env) throw invalid(T.changed(T[field]));
  const seen = new Set<string>();
  let cursor = "";
  do {
    seen.add(cursor);
    const page = await readCandidates(env, field, selected.id, cursor, signal);
    const item = page.items.find(row => row.id === selected.id);
    if (item) {
      if (item.disabled) throw invalid(item.disabledReason || T.unavailable);
      if (item.name !== selected.name) throw invalid(T.changed(T[field]));
      return;
    }
    cursor = page.nextCursor || "";
  } while (cursor && !seen.has(cursor));
  throw invalid(T.changed(T[field]));
}

// 写入前重新读取，不复用展示列表的缓存。关闭抽屉、切换环境时连同尚未完成的确认一起失效。
export function useCandidateCheck(env: string, active: boolean) {
  const controller = useRef<AbortController | null>(null);
  useLayoutEffect(() => {
    if (!active) return;
    const current = new AbortController();
    controller.current = current;
    return () => current.abort();
  }, [env, active]);

  return async (target: Selection, application?: Selection) => {
    const signal = controller.current?.signal;
    if (!signal || signal.aborted) throw new Error(T.closed);
    try {
      await Promise.all([
        verify(env, "environment", target, signal),
        application && verify(env, "application", application, signal),
      ]);
    } catch (error) {
      if (signal.aborted) throw new Error(T.closed);
      if (isApiError(error) && error.status === 422) throw error;
      throw new Error(accessError(error) || T.checkFailed);
    }
    if (signal.aborted) throw new Error(T.closed);
  };
}
