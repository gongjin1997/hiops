import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import type { Access } from "./access";
import { artifacts, artifactOK, belongs, check, valid, type Artifact } from "./data";
import L from "./messages.json";

const bytes = (v: string) => new TextEncoder().encode(v).length;
export function acceptable(file: File | undefined): file is File {
  return !!file && valid(file.name) && bytes(file.name) <= 255 && file.size > 0 && file.size <= 128 * 1024 * 1024;
}
export async function digest(blob: Blob) {
  if (!globalThis.crypto?.subtle) throw new Error(L.checksumMissing);
  const data = await crypto.subtle.digest("SHA-256", await blob.arrayBuffer());
  return Array.from(new Uint8Array(data), b => b.toString(16).padStart(2, "0")).join("");
}
export function matches(expected: Artifact, actual?: Artifact) {
  return !!actual && artifactOK(actual) && actual.id === expected.id && actual.name === expected.name &&
    actual.filename === expected.filename && actual.version === expected.version &&
    actual.sha256 === expected.sha256 && actual.size === expected.size;
}
export async function upload(s: Access, name: string, version: string, file: File, signal: AbortSignal) {
  if (!s.upload || !acceptable(file) || !name || !version || bytes(name) > 128 || bytes(version) > 64) throw new Error(L.invalid);
  const sha256 = await digest(file);
  const data = new FormData();
  data.append("name", name);
  data.append("version", version);
  data.append("file", file);
  check(s, signal);
  const result = await api.post<Artifact & { projectId?: string }>(envApi(s.env, "/artifacts"), data, { signal, expectedStatus: 201 });
  check(s, signal);
  const expected = { id: result?.id, name, version, filename: file.name, size: file.size, sha256 };
  if (!belongs(result, s.env) || !matches(expected, result)) throw new Error(L.verifyFailed);
  const rows = await artifacts(s, signal);
  if (!matches(expected, rows.find(row => row.id === expected.id))) throw new Error(L.verifyFailed);
  return { rows, id: expected.id };
}

export async function download(s: Access, row: Artifact, signal: AbortSignal) {
  if (!s.artifact || !artifactOK(row)) throw new Error(L.invalid);
  check(s, signal);
  const blob = await api.get<Blob>(envApi(s.env, "/artifacts/" + enc(row.id) + "/download"), {
    signal, expectedStatus: 200, responseType: "blob", headers: { "Cache-Control": "no-store" },
  });
  if (blob.size !== row.size || await digest(blob) !== row.sha256) throw new Error(L.verifyFailed);
  check(s, signal);
  const link = document.createElement("a");
  link.download = row.filename;
  link.href = URL.createObjectURL(blob);
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(link.href), 30000);
}
