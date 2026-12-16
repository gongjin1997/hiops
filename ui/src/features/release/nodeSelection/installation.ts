import type { NodeOpt } from "../api";
import T from "./text.json";

type Known = {
  state: "known"; application: string; releaseId: string; taskId: string; operation: string;
  artifactId: string; artifactName: string; artifactVersion: string;
  previousArtifactId?: string; previousArtifactVersion?: string;
};
export type Installation = Known | { state: "unknown" | "unregistered" | "unavailable"; application: string };
export type Option = Pick<NodeOpt, "id" | "name" | "address" | "environment"> & { installation?: Installation };
export type VersionState = keyof typeof T.versions;

const text = (v: unknown) => typeof v === "string" && !!v.trim() && v.trim() === v && !/\p{Cc}/u.test(v);
export function readInstallation(value: Installation | undefined, application?: string): Installation | undefined {
  if (value === undefined) return;
  if (!application || value?.application !== application) throw new Error(T.failed);
  if (value.state === "unknown" || value.state === "unregistered" || value.state === "unavailable")
    return { application, state: value.state };
  if (value.state !== "known") throw new Error(T.failed);
  const { releaseId, taskId, operation, artifactId, artifactName, artifactVersion, previousArtifactId, previousArtifactVersion } = value;
  if (![releaseId, taskId, operation, artifactId, artifactName, artifactVersion].every(text) ||
    ((previousArtifactId !== undefined || previousArtifactVersion !== undefined) &&
      (!text(previousArtifactId) || !text(previousArtifactVersion)))) throw new Error(T.failed);
  return { state: "known", application, releaseId, taskId, operation, artifactId, artifactName, artifactVersion, previousArtifactId, previousArtifactVersion };
}

// Only a confirmed installation of this target can attest its predecessor. A rollback edge in the
// opposite direction, display names and version ordering cannot establish this relationship.
export function predecessor(rows: Option[], target: string) {
  const ids = new Set<string>();
  for (const { installation: item } of rows) {
    if (item?.state === "known" && item.artifactId === target && item.previousArtifactId && item.previousArtifactId !== target)
      ids.add(item.previousArtifactId);
  }
  if (ids.size === 1) return [...ids][0];
}
export function classify(row: Option, target: string, previous?: string): VersionState {
  const it = row.installation;
  if (it?.state === "unregistered") return "idle";
  if (!target || it?.state !== "known") return "unknown";
  if (it.artifactId === target) return "v1";
  return it.artifactId === previous ? "v2" : "v3";
}
export function canShowUpgrade(state: VersionState) {
  return state === "v2" || state === "v3";
}
export function stableNodes(selected: string[], old: Option[], current: Option[], target: string) {
  const before = new Map(old.map(n => [n.id, n]));
  const after = new Map(current.map(n => [n.id, n]));
  const previous = predecessor(old, target);
  const now = predecessor(current, target);
  return selected.every(id => {
    const a = before.get(id), b = after.get(id);
    return a && b && a.environment === b.environment && a.address === b.address &&
      JSON.stringify(a.installation) === JSON.stringify(b.installation) &&
      classify(a, target, previous) === classify(b, target, now);
  });
}
export function toggleSelection(ids: Set<string>, page: string[], add: boolean) {
  const next = new Set(ids);
  for (const id of page) {
    if (add) next.add(id);
    else next.delete(id);
  }
  return next.size <= 100 ? next : undefined;
}
