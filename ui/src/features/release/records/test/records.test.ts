import { expect, it } from "vitest";
import type { ReleaseRecord } from "../../api";
import type { Access } from "../../catalog/access";
import { latestSeq, merge, progress } from "../events";
import { readPage } from "../read";

const item = { id: "a", projectId: "e", environment: "east", application: "test", status: "failed" } as ReleaseRecord;
const data = { items: [item], next: "opaque%+==" };
const list = { filters: { application: "test", environment: "east", status: "failed" }, q: "", before: "prev" };
const s = { env: "e" } as Access;
const event = (seq: string) => ({ seq, message: "", kind: "deploy", status: "running", progress: 1, createdAt: "" });

it("uses opaque next unchanged", () => expect(readPage(s, data, list)).toEqual(data));
it.each([{ projectId: "other" }, { application: "other" }, { environment: "west" }, { status: "queued" }, { id: "" }])("ignoring a requested constraint fails closed %o", change => {
  expect(() => readPage(s, { items: [{ ...item, ...change }] }, list)).toThrow();
});
it("rejects cycling pages and duplicate ids", () => {
  expect(() => readPage(s, { ...data, next: "prev" }, list)).toThrow();
  expect(() => readPage(s, { items: [item, item] }, list)).toThrow();
});
it("merges history and reconnect without losing 64-bit precision", () => {
  const seq = ["2", "11", "9007199254740992", "9007199254740993"];
  expect(merge(seq.slice(1).map(event), seq.slice(0, 3).map(event)).map(r => r.seq)).toEqual(seq);
  expect(latestSeq(seq.map(event))).toBe("9007199254740993");
  expect(latestSeq([])).toBe("0");
});
it.each([{ seq: "0" }, { seq: "001" }, { seq: "3" }, { seq: 2 }, { projectId: "other" }, { releaseId: "other" }])("rejects malformed event %o", change => {
  expect(() => progress({ ...event("2"), ...change }, "2", "e", "a")).toThrow();
});
it("accepts a matching event", () => expect(progress(event("2"), "2", "e", "a")).toEqual(event("2")));
