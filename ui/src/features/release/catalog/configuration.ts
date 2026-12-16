import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import type { Access } from "./access";
import { belongs, check, history, revision, type Configuration, type Revision } from "./data";
import { sameOwner } from "./ownership";
import L from "./messages.json";

export const contentOK = (value: string) => !value.includes("\0") && new TextEncoder().encode(value).length <= 1024 * 1024;
export async function saveConfig(s: Access, file: Pick<Revision, "name" | "environment" | "application">, before: Configuration | undefined, content: string, signal: AbortSignal) {
  if (!s.edit || !contentOK(content) || (!before && !s.settings)) throw new Error(L.invalid);
  check(s, signal);
  type Result = Configuration & { projectId?: string };
  const root = envApi(s.env, "/configs");
  const result = before
    ? await api.put<Result>(root + "/" + enc(before.id), { expectedVersion: before.version, content }, { signal, expectedStatus: 200 })
    : await api.post<Result>(root, { name: file.name, environment: file.environment, application: file.application, content }, { signal, expectedStatus: 201 });
  check(s, signal);
  if (!belongs(result, s.env) || !sameOwner(result, file) || result.name !== file.name ||
    result.content !== content || result.version !== (before?.version ?? 0) + 1 ||
    (before && (result.id !== before.id || result.versionId === before.versionId))) throw new Error(L.unconfirmed);
  const saved = revision(result);
  const rows = await history(s, saved, signal).catch(() => { throw new Error(L.unconfirmed); });
  if (!rows.some(r => r.versionId === saved.versionId && r.version === saved.version && r.content === content)) throw new Error(L.unconfirmed);
  return saved;
}
