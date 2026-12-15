import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import L from "./messages.json";

type Entry = Record<string, unknown>;
const row = (v: unknown): v is Entry => !!v && typeof v === "object" && !Array.isArray(v);
const clean = (s: unknown): s is string => typeof s === "string" && !!s && s === s.trim() && !/\p{Cc}/u.test(s);
const id = (s: unknown): s is string => clean(s) && s !== "." && s !== ".." && !s.includes("/");
const belongs = (item: Entry, env: string) =>
  [item.envId, item.environmentId, item.projectId].every(value => value == null || value === "" || value === env);

export type Target = { env: string; service: string; revisionId: string };
export type Version = { id: string; version: string; product: string; scope: string };
export type Snapshot = { product: string; ref: string; name: string };
export type Sources = { versions: Version[]; snapshots: Snapshot[] };
export type Request = { signal: AbortSignal; current: () => boolean };
export class InvalidSource extends Error {}

export const validTarget = (t: Target) => id(t.service) && clean(t.revisionId);
export const manifestPath = (t: Target) => envApi(t.env, "/k8s/manifests/" + enc(t.service));

function items(data: unknown): Entry[] {
  if (!row(data) || !Array.isArray(data.items) || !data.items.every(row)) throw new InvalidSource(L.invalid);
  return data.items;
}

async function get(path: string, { signal, current }: Request, limit?: number) {
  if (!current()) throw new InvalidSource(L.denied);
  const data = await api.get<unknown>(path, {
    query: limit ? { limit } : undefined, expectedStatus: 200, signal, get skipAuthRedirect() { return !current(); },
  });
  if (!current()) throw new InvalidSource(L.denied);
  return data;
}

function version(item: Entry, env: string): Version | undefined {
  // 环境版本列表和详情在服务端限定就绪状态，旧响应不带 status。
  if (!id(item.id) || !clean(item.product) || !clean(item.version) ||
    (item.status !== undefined && item.status !== "ready") || !belongs(item, env)) return;
  if (item.scope === "platform" || (item.scope === "env_local" && item.envId === env)) {
    return { id: item.id, product: item.product, version: item.version, scope: item.scope };
  }
}

export function catalog(data: unknown, env: string, sourceId?: string) {
  const versions = items(data).map(value => version(value, env)).filter((v): v is Version => !!v);
  if (new Set(versions.map(v => v.id)).size !== versions.length) throw new InvalidSource(L.invalid);
  if (!sourceId) return versions;
  const source = versions.find(v => v.id === sourceId);
  if (!source) throw new InvalidSource(L.product);
  return versions.filter(v => v.product === source.product);
}

export function snapshots(data: unknown, env: string): Snapshot[] {
  const found = new Map<string, Snapshot>();
  for (const project of items(data)) {
    const { paramSnapshotId: ref, product, name } = project;
    if (!id(ref) || ref === "current" || !clean(product) || project.envId !== env) continue;
    if (found.has(ref) && found.get(ref)?.product !== product) throw new InvalidSource(L.parameters);
    found.set(ref, { ref, product, name: clean(name) ? name : ref });
  }
  return [...found.values()];
}

export async function sources(t: Target, request: Request): Promise<Sources> {
  if (!validTarget(t)) throw new InvalidSource(L.revision);
  const response = await get(manifestPath(t) + "/revisions", request);
  const hits = items(response).filter(r => r.id === t.revisionId);
  const r = hits[0];
  if (hits.length !== 1 || !row(response) || !belongs(response, t.env) ||
    (response.serviceName !== undefined && response.serviceName !== t.service) ||
    r.envId !== t.env || !belongs(r, t.env) || r.serviceName !== t.service ||
    (r.status !== "active" && r.status !== "superseded")) throw new InvalidSource(L.revision);
  const source = r.sourceVersionId;
  if (source != null && source !== "" && !id(source)) throw new InvalidSource(L.product);
  const versions = catalog(await get(envApi(t.env, "/product-versions"), request, 200), t.env, clean(source) ? source : undefined);
  if (!versions.length) throw new InvalidSource(L.versions);
  const projects = await get(envApi(t.env, "/delivery/projects"), request, 200);
  return { versions, snapshots: snapshots(projects, t.env) };
}

export async function checkVersion(t: Target, choice: Version, request: Request) {
  const data = await get("/system/product-versions/" + enc(choice.id), request);
  const actual = row(data) && version(data, t.env);
  if (!actual || actual.id !== choice.id || actual.product !== choice.product || actual.version !== choice.version ||
    actual.scope !== choice.scope || !row(data) || !Array.isArray(data.services) ||
    !data.services.some(s => row(s) && s.name === t.service && s.deployMode === "container")) {
    throw new InvalidSource(L.version);
  }
  return choice;
}
