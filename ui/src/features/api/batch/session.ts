import { useQuery, type QueryClient } from "@tanstack/react-query";
import { readCandidates } from "@/components/EnvironmentCandidate/api";
import { authKeys, type Me, type Navigation } from "@/lib/auth";
import { api, type Query } from "@/lib/request/client";
import { envApi } from "@/lib/env";
import { gatewayKeys, type GatewayRule } from "../api";
import { labels } from "../tags/value";
import { validate, type Receipt, type payload } from "./model";
import L from "./messages.json";

export function session(env: string, me?: Me, nav?: Navigation) {
  if (!me?.user?.id || nav?.environmentId !== env || !nav.permissions.includes("gateway.rule:read")) return;
  const write = nav.permissions.includes("gateway.rule:write");
  const apps = nav.permissions.includes("env.settings:read");
  return { env, write, apps, key: JSON.stringify([env, me.user.id, me.user.subjectType, write, apps]) };
}

export type Session = NonNullable<ReturnType<typeof session>>;
export const listKey = (s: Session) => [...gatewayKeys.rules(s.env), "batch", s.key];

export function current(client: QueryClient, s: Session) {
  const me = client.getQueryState<Me>(authKeys.me);
  const nav = client.getQueryState<Navigation>(authKeys.navigation(s.env));
  return me?.status === "success" && nav?.status === "success" && nav.fetchStatus === "idle" &&
    me.fetchStatus === "idle" && session(s.env, me.data, nav.data)?.key === s.key;
}

export async function verify(s: Session, signal: AbortSignal) {
  const auth = { signal, skipAuthRedirect: true, expectedStatus: 200 };
  const me = await api.get<Me>("/me", auth);
  if (signal.aborted) throw new Error(L.revoked);
  const nav = await api.get<Navigation>("/me/navigation", { ...auth, query: { environment: s.env } });
  if (session(s.env, me, nav)?.key !== s.key) throw new Error(L.revoked);
}

export async function readRules(s: Session, signal: AbortSignal, query?: Query) {
  const result = await api.get<{ items: GatewayRule[]; total: number }>(envApi(s.env, "/gateway/rules"),
    { query, signal, expectedStatus: 200, get skipAuthRedirect() { return signal.aborted; } });
  validate(result);
  result.items.forEach(row => labels(row.tags));
  return result;
}

export function useRuleList(s: Session) {
  return useQuery({ queryKey: listKey(s), queryFn: ({ signal }) => readRules(s, signal), gcTime: 0, retry: false,
    staleTime: 0, refetchOnWindowFocus: false, refetchOnReconnect: false });
}

export async function applications(s: Session, signal: AbortSignal) {
  if (!s.apps || !s.write) throw new Error(L.revoked);
  const options = new Map<string, { value: string; label: string; disabled: boolean }>();
  const seen = new Set<string>();
  let cursor = "";
  do {
    if (seen.has(cursor) || signal.aborted) throw new Error(L.unavailable);
    seen.add(cursor);
    const page = await readCandidates(s.env, "application", "", cursor, signal);
    for (const app of page.items) {
      if (!app.id || options.has(app.id)) throw new Error(L.unavailable);
      options.set(app.id, { value: app.id, label: app.name === app.id ? app.id : `${app.name} (${app.id})`, disabled: !!app.disabled });
    }
    cursor = page.nextCursor || "";
  } while (cursor);
  return [...options.values()];
}

export function submit(s: Session, body: ReturnType<typeof payload>, signal: AbortSignal) {
  if (!s.write || (body.action === "grant" && !s.apps) || signal.aborted) throw new Error(L.revoked);
  return api.post<Receipt>(envApi(s.env, "/gateway/rules/batch"), body, {
    signal, expectedStatus: 200, get skipAuthRedirect() { return signal.aborted; },
  });
}
