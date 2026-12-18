import { afterEach, expect, it, vi } from "vitest";
import { api } from "@/lib/request/client";
import type { Access } from "../access";
import { artifacts, configs, history, metadata, nodes, revision, verifyRelease } from "../data";
import { contentOK, saveConfig } from "../configuration";
import { acceptable, matches } from "../transfers";

const s: Access = { env: "e", key: "test", current: () => true, settings: true, artifact: true, config: true, upload: true, edit: true, create: true };
const artifact = { id: "a", filename: "a.tgz", name: "artifact", version: "2", size: 8, sha256: "e".repeat(64) };
const file = { id: "cfg", environment: "east", name: "example", version: 1, versionId: "rev1", content: "one" };
const newer = { ...file, version: 2, versionId: "rev2", content: "two" };
const node = { id: "host", environment: "east", projectId: "e", name: "h" };
const payload = { environment: "east", application: "app", name: "test", artifactId: "a", configVersionId: "rev1", nodeIds: ["host"] };
const request = new AbortController();
const signal = request.signal;
afterEach(() => vi.restoreAllMocks());

it.each([0, 1, 128 * 2**20, 128 * 2**20 + 1])("artifact length %i", size => {
  expect(acceptable({ name: "sample", size } as File)).toBe(size > 0 && size <= 128 * 2**20);
});
it.each([".", "..", "bad/name", "\\bad", "a\nb"])("invalid filename %s", name => {
  expect(acceptable({ name, size: 1 } as File)).toBe(false);
});
it.each(["id", "version", "size", "name", "filename", "sha256"])("receipt mismatch %s", key => {
  expect(matches(artifact, { ...artifact, [key]: "mismatch" })).toBe(false);
});
it("checks UTF-8 content size and rejects NUL", () => {
  expect(contentOK("a".repeat(1024 * 1024))).toBe(true);
  expect(contentOK("码".repeat(350000))).toBe(false);
  expect(contentOK("x\0")).toBe(false);
});
it("does not expose configuration content in options", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ items: [newer] });
  expect(await configs(s, signal)).toEqual([revision(newer)]);
  expect(revision(file)).not.toHaveProperty("content");
});
it.each([{ id: "other" }, { projectId: "foreign" }, { name: "changed" }, { environment: "west" }, { versionId: "" }])("rejects crossed history %o", change => {
  vi.spyOn(api, "get").mockResolvedValue({ items: [{ ...newer, ...change }] });
  return expect(history(s, file, signal)).rejects.toThrow();
});
it("does not send a file id as a revision id", async () => {
  vi.spyOn(api, "get").mockImplementation(async path => ({ items: path.endsWith("/nodes") ? [node] :
    path.endsWith("/versions") ? [file, newer] : path.endsWith("/configs") ? [newer] : [artifact] }));
  await verifyRelease(s, payload, file, artifact, signal);
  await expect(verifyRelease(s, { ...payload, configVersionId: file.id }, file, artifact, signal)).rejects.toThrow();
});
it("refuses repeated nodes and more than 1000 nodes", async () => {
  for (const nodeIds of [[], ["host", "host"], Array.from({ length: 1001 }, (_, i) => String(i))])
    await expect(verifyRelease(s, { ...payload, nodeIds }, file, artifact, signal)).rejects.toThrow();
});
it("only lists active matching nodes", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ items: [node, { ...node, id: "b", environment: "west" }, { ...node, id: "c", disabledAt: "now" }] });
  expect((await nodes(s, "east", signal)).map(n => n.id)).toEqual(["host"]);
});
it("clears stale identity and cross-environment results", async () => {
  const read = vi.spyOn(api, "get").mockResolvedValue({ items: [{ ...artifact, projectId: "e2" }] });
  await expect(artifacts(s, signal)).rejects.toThrow();
  await expect(artifacts({ ...s, current: () => false }, signal)).rejects.toThrow();
  await expect(artifacts({ ...s, env: "e2", artifact: false }, signal)).rejects.toThrow();
  expect(read).toHaveBeenCalledTimes(1);
});
it("requires readback of the returned revision", async () => {
  const update = vi.spyOn(api, "put").mockResolvedValue(newer);
  vi.spyOn(api, "get").mockResolvedValue({ items: [file] });
  await expect(saveConfig(s, file, file, newer.content, signal)).rejects.toThrow();
  expect(update).toHaveBeenCalledWith("/environments/e/configs/cfg", { expectedVersion: 1, content: newer.content }, expect.anything());
});

it.each(["executable", "elasticsearch-tar"] as const)("preserves declared format %s", packageFormat => {
  expect(metadata({ ...artifact, packageFormat, filename: "same.txt" }).packageFormat).toBe(packageFormat);
});
it("does not infer format from filename or credit migration", () => {
  expect(metadata({ ...artifact, filename: "elasticsearch.tar.gz", createdBy: "migration", createdAt: "2026-12-15T00:00:00Z" }))
    .toEqual({ createdBy: undefined, createdAt: undefined, packageFormat: undefined });
});
