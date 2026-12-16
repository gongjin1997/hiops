import { afterEach, expect, it, vi } from "vitest";
import { api } from "@/lib/request/client";
import type { Access } from "../access";
import { configs, history, revision } from "../data";
import { saveConfig } from "../configuration";
import { applicationOf, eligible, sameOwner } from "../ownership";
import { recheck } from "../../deploySteps/model";

const s: Access = { env: "main", key: "test", current: () => true, config: true, edit: true, artifact: true, upload: true, settings: true, create: true };
const signal = new AbortController().signal;
const file = { id: "f", name: "settings", environment: "east", application: "orders", version: 1, versionId: "v1", content: "" };
const other = { ...file, id: "g", application: "billing", versionId: "v2" };
const legacy = { ...file, id: "h", application: undefined, versionId: "v3" };
afterEach(() => vi.restoreAllMocks());
it.each([null, 0, {}, "", " ", "x ", "x\t", false])("does not reinterpret invalid ownership as unassigned %#", application => {
  expect(() => applicationOf({ application: application as string })).toThrow();
});
it.each([file, other, legacy])("reads the returned owner only %#", row => {
  const input = { ...row, appId: "main" };
  const value = revision(input);
  expect(value.application).toEqual(row.application);
  expect(value).not.toHaveProperty("content");
  expect(eligible(value, file.application, "east")).toBe(row !== other);
  expect(eligible(value, "orders", "west")).toBe(false);
  expect(eligible(value, "", "east")).toBe(false);
});
it("reads the intersection, refusing ignored server filters", async () => {
  const get = vi.spyOn(api, "get").mockResolvedValueOnce({ items: [file] }).mockResolvedValueOnce({ items: [legacy] });
  expect(await configs(s, signal, "east", "orders")).toEqual([revision(file)]);
  expect(get).toHaveBeenCalledWith("/environments/main/configs", expect.objectContaining({ query: { application: "orders", environment: "east" } }));
  await expect(configs(s, signal, "east", "orders")).rejects.toThrow();
});
it.each([other, legacy, { ...file, environment: "west" }])("rejects reassignment in any history row %#", row => {
  expect(sameOwner(file, row)).toBe(false);
  vi.spyOn(api, "get").mockResolvedValue({ items: [file, { ...row, id: file.id, version: 2, versionId: "next" }] });
  return expect(history(s, file, signal)).rejects.toThrow();
});
it("does not attach an owner to updates or accept a changed owner", async () => {
  const put = vi.spyOn(api, "put").mockResolvedValue({ ...file, application: "billing", version: 2, versionId: "next" });
  await expect(saveConfig(s, file, file, "", signal)).rejects.toThrow();
  expect(put.mock.calls[0][1]).toEqual({ content: "", expectedVersion: 1 });
});
it.each([file, legacy])("binds only at creation and checks the no-content legacy case %#", async row => {
  const create = vi.spyOn(api, "post").mockResolvedValue(row);
  vi.spyOn(api, "get").mockResolvedValue({ items: [row] });
  expect(await saveConfig(s, row, undefined, "", signal)).toEqual(revision(row));
  expect(JSON.parse(JSON.stringify(create.mock.calls[0][1]))).toEqual({ name: row.name, environment: row.environment, content: "", ...(row.application && { application: row.application }) });
});
it.each([
  ["orders", "v1", "billing", "v2", true],
  ["orders", "v1", "billing", "v1", false],
  ["orders", "v3", "billing", "v3", true],
  ["orders", "v2", "billing", "v2", false],
  ["removed", "v3", "billing", "v3", false],
])("checks each step of a shared target %s %s %s %s", async (a, va, b, vb, ok) => {
  const test = (application: string, configVersionId: string) => ({ release: { application, environment: "east", configVersionId, artifactId: "pkg", nodeIds: ["node"], name: "test" } });
  const rows = [file, other, legacy];
  vi.spyOn(api, "get").mockImplementation(async path => {
    const last = path.split("/").pop()!;
    const data: Record<string, unknown[]> = {
      applications: [{ id: "orders", name: "orders" }, { id: "billing", name: "billing" }],
      "deployment-targets": [{ id: "east", name: "east" }], artifacts: [{ id: "pkg", name: "a", version: "1" }],
      nodes: [{ id: "node", name: "n", projectId: "main", environment: "east" }],
      configs: rows, versions: rows.filter(r => path.endsWith("/" + r.id + "/versions")),
    };
    return { items: data[last] };
  });
  const result = await recheck("main", [test(a, va), test(b, vb)], signal);
  expect(!result).toBe(ok);
});
