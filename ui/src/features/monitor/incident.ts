import type { ReactNode } from "react";
import { msg } from "@/i18n";
import { internalError } from "@/components/Notice/RequestError";
import { isApiError } from "@/lib/request/errors";
import type { Incident } from "./api";
import T from "./incidentMessages.json";

export type IncidentAction = "ack" | "close";
const utf8 = new TextEncoder();

// 对齐 Go strings.TrimSpace 的 Unicode White_Space 集合。上限与 NUL 检查使用未改写的原串。
export function incidentReasonError(raw: string): string | undefined {
  if (raw.includes("\0")) return T.nul;
  if (raw.length > 2400 || utf8.encode(raw).length > 2400) return T.long;
  const content = raw.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
  if (!content) return msg.monitor.alerts.reasonRequired;
  if (utf8.encode(content).length < 3) return T.short;
}

export function allowsIncidentAction(item: Incident, action: IncidentAction) {
  return Number.isSafeInteger(item.id) && item.id > 0 && Number.isInteger(item.revision)
    && item.revision > 0 && item.revision <= 2147483647
    && (item.state === "open" || (action === "close" && item.state === "acknowledged"));
}

export interface IncidentProblem {
  reason?: string;
  notice?: ReactNode;
  reread?: boolean;
  locked?: boolean;
}

export function incidentProblem(error: unknown): IncidentProblem {
  const failure = internalError(error);
  if (failure) return { notice: failure.content ?? failure.text };
  if (!isApiError(error)) return { notice: T.unknown };
  if (error.status === 403 || error.status === 401) return { notice: T.denied, locked: true };
  if (error.status === 404) return { notice: T.unavailable, locked: true };
  if (error.status !== 422 && error.status !== 400) return { notice: T.unknown };

  // 说明是唯一可编辑字段。不要把未知路径、内部字段名或处置原文放进提示。
  const fields = error.details.fields;
  if (!Array.isArray(fields) || !fields.length) return { notice: T.invalid };
  const problem: IncidentProblem = {};
  for (const issue of fields) {
    switch (issue?.field) {
      case "reason":
        problem.reason ??= issue.message === T.reasonType ? T.reasonType : T.reason;
        break;
      case "revision":
        problem.notice = T.revision;
        problem.reread = true;
        break;
      case "action":
        problem.notice ??= T.action;
        break;
      default:
        problem.notice ??= T.invalid;
    }
  }
  return problem;
}
