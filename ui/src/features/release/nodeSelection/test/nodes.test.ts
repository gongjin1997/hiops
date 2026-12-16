import { afterEach, expect, it, vi } from "vitest";
import { api } from "@/lib/request/client";
import type { ReleaseNodeTask } from "../../api";
import { nodes } from "../../catalog/data";
import type { Access } from "../../catalog/access";
import { classify, canShowUpgrade, predecessor, readInstallation, stableNodes, toggleSelection, type Option } from "../installation";
import { eventsFor, progressGrid, progressState, validTasks, versionGrid } from "../tasks";

const application = "orders";
const make = (id: string, artifactId: string, previous?: string): Option => ({
  name: "same", address: id, environment: "east", id,
  installation: { state: "known", application, artifactId, artifactName: "same", artifactVersion: "2.0",
    releaseId: "release", taskId: "task-" + id, operation: "deploy",
    ...(previous ? { previousArtifactId: previous, previousArtifactVersion: "1" } : {}) },
});
const now = make("n1", "target", "prior");
const prior = make("n2", "prior");
const rollback = make("n3", "prior", "target");
const other = make("n4", "different");
const all = [now, prior, rollback, other];
afterEach(() => vi.restoreAllMocks());

it("uses a unique edge on the target artifact only", () => {
  expect(predecessor(all, "target")).toBe("prior");
  expect(predecessor([rollback, prior, other], "target")).toBeUndefined();
  expect(predecessor([...all, make("n5", "target", "another")], "target")).toBeUndefined();
  expect(all.map(row => classify(row, "target", "prior"))).toEqual(["v1", "v2", "v2", "v3"]);
  expect(classify(prior, "target")).toBe("v3");
});
it.each(["unknown", "unregistered", "unavailable"] as const)("does not infer an upgrade from %s", state => {
  const installation = readInstallation({ state, application }, application);
  expect(canShowUpgrade(classify({ ...now, installation }, "target"))).toBe(false);
});
it.each([undefined, "unknown", "unregistered"] as const)("legacy or unverified data stays distinct %#", state => {
  const installation = state ? { state, application } : undefined;
  expect(classify({ ...other, installation }, "target")).toBe(state === "unregistered" ? "idle" : "unknown");
});
it.each([{ application: "other" }, { artifactId: "" }, { releaseId: "" }, { taskId: "" }, { previousArtifactVersion: undefined }])("rejects incomplete or crossed installation %#", change => {
  expect(() => readInstallation({ ...now.installation!, ...change }, application)).toThrow();
});
it("rejects changed confirmation, address, disappearance and ambiguous predecessor", () => {
  expect(stableNodes(["n1"], all, [...all].reverse(), "target")).toBe(true);
  expect(stableNodes(["n1"], all, [make("n1", "prior")], "target")).toBe(false);
  expect(stableNodes(["n1"], all, [{ ...now, address: "changed" }], "target")).toBe(false);
  expect(stableNodes(["n1"], all, [prior], "target")).toBe(false);
  expect(stableNodes(["n2"], all, [...all, make("n5", "target", "different")], "target")).toBe(false);
});
it("only requests the selected application and target, excluding unavailable and disabled", async () => {
  const read = vi.spyOn(api, "get").mockResolvedValue({ items: [
    { ...now, projectId: "env" }, { ...prior, projectId: "env", disabledAt: "now" },
    { ...other, projectId: "env", installation: { application, state: "unavailable" } },
    { ...rollback, projectId: "env", environment: "other" },
  ] });
  const session = { env: "env", current: () => true, create: true } as Access;
  const result = await nodes(session, "east", new AbortController().signal, application);
  expect(read).toHaveBeenCalledWith("/environments/env/nodes", expect.objectContaining({ query: { environment: "east", application } }));
  expect(result.map(x => x.id)).toEqual(["n1"]);
});
it("bulk selection is atomic at 100 and 101", () => {
  const eligible = Array.from({ length: 100 }, (_, i) => "n" + i);
  const first = toggleSelection(new Set<string>(), eligible, true)!;
  expect(first.size).toBe(100);
  expect(toggleSelection(first, ["n1", "n100"], true)).toBeUndefined();
  expect(first.size).toBe(100);
  expect(toggleSelection(first, eligible, false)?.size).toBe(0);
});
it.each([19, 20, 21, 100, 101])("view boundary %i", count => {
  expect(progressGrid(count)).toBe(count > 20);
  expect(versionGrid(count)).toBe(count >= 20);
});
it.each([["queued", "wait"], ["running", "run"], ["succeeded", "ok"], ["failed", "err"], ["cancelled", "skip"], ["other", "unknown"]])("keeps backend state %s", (value, expected) => {
  expect(progressState(value)).toBe(expected);
});
it("requires the same task and node, not names or array offsets", () => {
  const task = { id: "t", nodeId: "n", nodeName: "same" } as ReleaseNodeTask;
  const otherTask = { ...task, id: "t2", nodeId: "n2" };
  expect(validTasks([task, otherTask], "r", "env")).toBe(true);
  expect(validTasks([task, { ...otherTask, nodeId: "n" }], "r", "env")).toBe(false);
  expect(validTasks([task, { ...otherTask, id: "t" }], "r", "env")).toBe(false);
  const event = { seq: "42", taskId: "t", nodeId: "n", kind: "deploy", status: "failed", progress: 1, message: "", createdAt: "" };
  expect(eventsFor([{ ...event, taskId: "t2" }, { ...event, nodeId: "n2" }, event, { ...event, taskId: undefined }], task)).toEqual([event]);
});
