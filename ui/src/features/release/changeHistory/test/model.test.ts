import { expect, it } from "vitest";
import type { ChangeDetail, ChangePlan, ReleaseEvent, ReleaseNodeTask, ReleaseRecord } from "../../api";
import { decisions, matches, plannedBatches, readArchive, readPlans, results, title, values } from "../model";

const plan = {
  id: "p-a", state: "accepted", spec: { application: "orders", environment: "production", name: "same",
    batches: [["a"], ["b", "c"], ["d"]], artifactId: "pkg", configVersionId: "cfg" },
} as ChangePlan;
const options = { application: "orders", environment: "production", state: "accepted" };
const decisionsByRevision = ["submit", "approve", "start", "check", "start", "check", "accept"].map((action, i) =>
  ({ action, revision: i + 1, actor: "viewer", reason: "r" + i, at: "same-time" }));
const link = { index: 1, releaseId: "r", state: "failed" };
const data: ChangeDetail = { plan, batches: [link], history: decisionsByRevision };
const batch = plannedBatches(data)[1];
const task = (id: string) => ({ id: "t-" + id, nodeId: id, nodeName: "same", resultUncertain: id === "b" }) as ReleaseNodeTask;
const event = (id: string) => ({ taskId: "t-" + id, nodeId: id, kind: "task.failed" }) as ReleaseEvent;
const record = { ...plan.spec, id: "r", projectId: "env", nodes: [task("c"), task("b")],
  events: [event("b"), event("c"), { ...event("c"), taskId: "t-b" }, { ...event("b"), taskId: "" }] } as unknown as ReleaseRecord;

it("matches the three exact fields plus the existing search", () => {
  expect(matches(plan, options, "SAME")).toBe(true);
  expect(matches(plan, options, "p-a")).toBe(true);
  expect(matches(plan, options, "other")).toBe(false);
  expect(values([plan, plan], "application")).toEqual([{ value: "orders", label: "orders" }]);
});
it.each([{ application: "order" }, { application: "ORDERS" }, { environment: "prod" }, { state: "submitted" }])("does not approximate %o", changed => {
  expect(matches(plan, { ...options, ...changed }, "")).toBe(false);
});
it("does not rely on creation timestamp or display name", () => {
  const another = { ...plan, id: "p-b" };
  expect(readPlans([plan, another], "env")).toEqual([plan, another]);
  expect(() => readPlans([plan, plan], "env")).toThrow();
  expect(() => readPlans({ items: [plan], projectId: "peer" }, "env")).toThrow();
});
it("retains decision revision order, including gaps", () => {
  const first = readArchive({ ...data, history: [...data.history].reverse() }, "env", plan.id);
  expect(first.history).toEqual(data.history);
  expect(decisions(first.history, "approval")).toEqual([data.history[1]]);
  expect(decisions(first.history, "acceptance")).toEqual([data.history[6]]);
  expect(decisions([], "acceptance")).toEqual([]);
  expect(decisions([data.history[5]], "acceptance")).toEqual([]);
  expect(title("future")).toBe("future");
});
it("keeps reject evidence and no synthetic approval", () => {
  const row = { ...data.history[1], action: "reject" };
  expect(decisions([row], "approval")).toEqual([row]);
  expect(decisions([row], "acceptance")).toEqual([]);
});
it("blocks a mismatched change id, environment, or revision collision", () => {
  expect(() => readArchive(data, "env", "other")).toThrow();
  expect(() => readArchive({ ...data, projectId: "other" }, "env", plan.id)).toThrow();
  expect(() => readArchive({ ...data, history: [data.history[0], data.history[0]] }, "env", plan.id)).toThrow();
});
it("retains the second batch at index one when other links are absent", () => {
  expect(plannedBatches(data).map(r => r.link?.releaseId)).toEqual([undefined, "r", undefined]);
  expect(plannedBatches({ ...data, batches: [] }).every(r => !r.link)).toBe(true);
  expect(plannedBatches({ ...data, plan: { ...plan, spec: { ...plan.spec, batches: [] } } })).toEqual([]);
});
it.each([[link, link], [link, { ...link, index: 2 }], [{ ...link, releaseId: ".." }]])("does not follow ambiguous links %#", (...links) => {
  expect(plannedBatches({ ...data, batches: links.filter(Boolean) })[1].link).toBeUndefined();
});
it("maps original task and node ids irrespective of order", () => {
  const rows = results("env", plan, batch, record);
  expect(rows.map(r => r.id)).toEqual(["b", "c"]);
  expect(rows[0].events).toEqual([event("b")]);
  expect(rows[1].events).toEqual([event("c")]);
  expect(rows[0].task?.resultUncertain).toBe(true);
  const partial = results("env", plan, batch, { ...record, nodes: [task("c")] });
  expect(partial[0]).toEqual({ id: "b", task: undefined, events: [] });
});
it.each([{ id: "other" }, { projectId: "other" }, { environment: "other" }, { application: "other" },
  { configVersionId: "other" }, { artifactId: "other" }, { nodes: [task("other")] }, { nodes: [task("c"), task("c")] },
  { nodes: [task("b"), { ...task("c"), id: "t-b" }] }, { nodes: [{ ...task("b"), releaseId: "another" }] }])("rejects crossed release %#", change => {
  expect(() => results("env", plan, batch, { ...record, ...change })).toThrow();
});
