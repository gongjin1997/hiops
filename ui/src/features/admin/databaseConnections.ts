import type {
  DatabaseConnectionDetail, DatabaseConnectionInput, DatabaseConnectionList, DatabaseConnectionSummary, DatabaseConnectionTest,
} from "@/api/schema";
import { envApi } from "@/lib/env";
import { api, enc, newIdempotencyKey } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import D from "./databaseMessages.json";

export type Detail = DatabaseConnectionDetail;
export type Summary = DatabaseConnectionSummary;
export type Receipt = DatabaseConnectionTest;
export interface Fields {
  name: string;
  host: string;
  port: number;
  dbname: string;
  username: string;
  password?: string;
  sslmode: string;
  connect_timeout?: number;
  currentSchema?: string;
}

export const sslOptions = [
  { value: "verify-full", label: D.verifyFull },
  { value: "verify-ca", label: D.verifyCA },
  { value: "require", label: D.require },
  { value: "disable", label: D.disable },
];

export function initialFields(d?: Detail): Partial<Fields> {
  if (!d) return { port: 5432, sslmode: "verify-full" };
  const setting = (key: string) => d.settings?.find((s) => s.key === key)?.value;
  const timeout = setting("connect_timeout");
  return {
    name: d.name, host: d.host, port: d.port, dbname: d.dbname, username: d.username,
    sslmode: setting("sslmode") ?? "verify-full",
    connect_timeout: timeout ? Number(timeout) : undefined,
    currentSchema: setting("currentSchema"),
  };
}

export function targetChanged(d: Detail, fields: Partial<Fields>) {
  return fields.host?.trim().toLowerCase() !== d.host.toLowerCase() || fields.port !== d.port ||
    fields.sslmode !== initialFields(d).sslmode;
}

export function writeInput(v: Fields, original?: Detail): DatabaseConnectionInput {
  const settings = [{ key: "sslmode", value: v.sslmode }];
  if (v.connect_timeout != null) settings.push({ key: "connect_timeout", value: String(v.connect_timeout) });
  if (v.currentSchema?.trim()) settings.push({ key: "currentSchema", value: v.currentSchema.trim() });
  return {
    name: v.name.trim(), dbname: v.dbname.trim(), host: v.host.trim(), port: v.port,
    username: v.username.trim(), settings,
    ...(original && { revision: original.revision }),
    ...(v.password?.trim() && { password: v.password }),
  };
}

const direct = ["name", "host", "port", "dbname", "username", "password"] as const;
export function fieldName(path: string, input: DatabaseConnectionInput): keyof Fields | undefined {
  const match = /^settings\[(\d+)\]\.(key|value)$/.exec(path);
  if (!match) return direct.find((key) => key === path);
  const name = input.settings?.[Number(match[1])]?.key;
  if (name === "sslmode" || name === "currentSchema" || name === "connect_timeout") return name;
}

export function receiptFor(item: Summary) {
  return item.lastTest?.revision === item.revision ? item.lastTest : undefined;
}

export function requestError(e: unknown, fallback: string) {
  if (isApiError(e)) {
    if (e.status === 403 || e.status === 401) return D.denied;
    if (e.status === 404) return D.missing;
    if (e.status === 409) return D.conflict;
  }
  return fallback;
}

const path = (env: string) => envApi(env, "/database-connections");
const entry = (env: string, id: string) => `${path(env)}/${enc(id)}`;

export const databases = {
  list: (env: string, q: string, cursor: string, signal: AbortSignal) =>
    api.get<DatabaseConnectionList>(path(env), { query: { q, limit: 20, cursor }, signal }),
  detail: async (env: string, id: string, signal: AbortSignal) => {
    const d = await api.get<Detail>(entry(env, id), { signal });
    if (d.id !== id || !d.revision) throw new Error(D.failedResponse);
    return d;
  },
  save: (env: string, body: DatabaseConnectionInput, id?: string) =>
    id ? api.put<Detail>(entry(env, id), body) : api.post<Detail>(path(env), body, { idempotencyKey: newIdempotencyKey() }),
  test: (env: string, row: Summary, signal: AbortSignal) =>
    api.post<Receipt>(entry(env, row.id) + "/test", { revision: row.revision }, { signal, idempotencyKey: newIdempotencyKey() }),
};
