import { skipToken, useQuery } from "@tanstack/react-query";
import { authKeys, useNavigation, type Me } from "@/lib/auth";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import L from "./messages.json";

export type Option = { value: string; label: string };
type Candidate = { id: string; product: string; version: string; name: string };
type Page = { items: Candidate[]; nextCursor?: string };
const limit = 20;

export function useKitScope(env: string, validation?: string) {
  const nav = useNavigation(env);
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken });
  const user = me.data?.user;
  if (nav.error || me.error || !Array.isArray(nav.data?.permissions) || !nav.data.permissions.includes("delivery.project:read") ||
      (nav.data.environmentId !== undefined && nav.data.environmentId !== env)) return;
  return JSON.stringify([env, user?.subjectType, user?.id, validation]);
}

const valid = (row: Candidate) => typeof row?.id === "string" && !!row.id.trim() &&
  !/[\p{Cc}]/u.test(row.id) && row.id !== "." && row.id !== ".." &&
  typeof row.product === "string" && typeof row.version === "string" && typeof row.name === "string" &&
  Object.keys(row).every(k => ["id", "product", "version", "name"].includes(k));

export async function readVersions(env: string, q: string, cursor: string, signal: AbortSignal) {
  const result = await api.get<Page>(envApi(env, "/product-versions/candidates"), {
    signal, expectedStatus: 200, query: { q, limit, cursor },
    get skipAuthRedirect() { return signal.aborted; },
  });
  if (!Array.isArray(result?.items) || result.items.length > limit || !result.items.every(valid) ||
      new Set(result.items.map(row => row.id)).size !== result.items.length ||
      Object.keys(result).some(k => k !== "items" && k !== "nextCursor") ||
      (result.nextCursor !== undefined && (typeof result.nextCursor !== "string" ||
        !result.nextCursor.trim() || !result.items.length))) throw new Error(L.failed);
  return {
    options: result.items.map(({ id, product, version, name }) =>
      ({ value: id, label: [product, version, name].filter(Boolean).join(" · ") || id })),
    next: result.nextCursor,
  };
}

export function failure(error: unknown) {
  if (!isApiError(error)) return L.failed;
  if ([401, 403, 404].includes(error.status)) return L.denied;
  if (error.status === 400 && error.details.field === "cursor") return L.cursor;
  if (error.status === 400 && error.details.field === "q") return L.query;
  return L.failed;
}
