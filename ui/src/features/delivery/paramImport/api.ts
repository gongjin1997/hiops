import type { GlobalParamImportRequest, ServiceParamImportRequest } from "@/api/schema";
import { internalError } from "@/components/Notice/RequestError";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import type { Batch, ParamKind } from "./validate";
import L from "./messages.json";

export async function importParameters(env: string, kind: ParamKind, batch: Batch, idempotencyKey: string, signal: AbortSignal) {
  const body: GlobalParamImportRequest | ServiceParamImportRequest = { items: batch.items };
  const path = kind === "global" ? "/delivery/params/global/import" : "/delivery/params/services/import";
  const result = await api.post<{ imported?: unknown }>(envApi(env, path), body, { idempotencyKey, signal });
  const n = result?.imported;
  return typeof n === "number" && Number.isSafeInteger(n) && n >= 0 ? n : undefined;
}

export interface Refusal {
  message: string;
  retry: boolean;
  issues?: string[];
  internal?: string;
}

// Reject untrusted field paths and messages. Only a known column and local row label may reach the DOM.
export function refusal(error: unknown, batch: Batch): Refusal {
  if (!isApiError(error) || !error.status || error.status >= 500) {
    return { message: L.uncertain, retry: true, internal: internalError(error)?.text };
  }
  if (error.status === 403 || error.status === 401) return { message: L.denied, retry: false };
  if (error.status === 413) return { message: L.bodySize, retry: false };
  if (error.kind === "conflict") return { message: L.conflict, retry: false };
  if (error.kind === "validation") {
    const issues = new Set<string>();
    for (const { field } of error.fieldErrors) {
      const match = /^items\[(0|[1-9]\d*)\]\.(appid|mapping|key|value|sensitive|description)$/.exec(field);
      if (!match) continue;
      const index = Number(match[1]);
      if (!Number.isSafeInteger(index) || index >= batch.items.length) continue;
      const location = batch.locations[index];
      const reason = error.status === 422 && match[2] === "value" ? L.rejectedValue : L.field;
      if (location) issues.add(location + " · " + match[2] + " · " + reason);
    }
    return { message: L.invalid, retry: false, issues: [...issues] };
  }
  return { message: L.failed, retry: false };
}
