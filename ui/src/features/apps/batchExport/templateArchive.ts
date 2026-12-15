import type { DeployTemplate } from "../api";
import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { hasRevision, validVersion } from "../versions/requests";

export type ExportChoice = Pick<DeployTemplate, "id" | "name" | "version"> & { revision: string };
type ReadResult = { state: "verified"; bytes: Uint8Array } | { state: "denied" | "failed" | "stale" | "mismatch" };
export type ExportState = ReadResult["state"] | "reading";

export function exportable(row: DeployTemplate): row is DeployTemplate & ExportChoice {
  return (
    typeof row.id === "string" &&
    !!row.id.trim() &&
    typeof row.name === "string" &&
    row.id !== "." &&
    row.id !== ".." &&
    typeof row.version === "string" &&
    validVersion(row.version) &&
    hasRevision(row.revision)
  );
}

// 只保留单层文件名，序号同时避开同名、截短、大小写及规范化后的重名。
function part(value: string) {
  const normalized = value
    .normalize("NFC")
    .replace(/[^\p{L}\p{N}._-]+/gu, "_")
    .replace(/\.{2,}/g, "_");
  return (
    Array.from(normalized)
      .slice(0, 24)
      .join("")
      .replace(/^[._-]+|[._-]+$/g, "") || "template"
  );
}

export function entryName(row: ExportChoice, index: number) {
  return [String(index + 1).padStart(3, "0"), part(row.name), part(row.version)].join("-") + ".json";
}

export async function readExport(env: string, { id, version, revision }: ExportChoice): Promise<ReadResult> {
  try {
    // 单版导出原始字节直接入包。解析得到的数值不能重新写回文件（例如 64 位 stepId）。
    const body = await api.get<Blob>(envApi(env, `/deploy/templates/${enc(id)}/export`), {
      query: { version, revision },
      responseType: "blob",
      expectedStatus: 200,
    });
    const bytes = new Uint8Array(await body.arrayBuffer());
    const file = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
    const row = file?.template;
    if (file?.formatVersion !== 2 || row?.id !== id || row.version !== version || row.revision !== revision)
      return { state: "mismatch" };
    return { state: "verified", bytes };
  } catch (error) {
    if (isApiError(error)) {
      if ([401, 403].includes(error.status)) return { state: "denied" };
      if ([404, 409, 412].includes(error.status)) return { state: "stale" };
    }
    return { state: "failed" };
  }
}

export async function prepareArchive(entries: Record<string, Uint8Array>) {
  const { zipSync } = await import("three/addons/libs/fflate.module.js");
  return new Blob([zipSync(entries, { level: 0 })], { type: "application/zip" });
}

export function requestDownload(archive: Blob) {
  const url = URL.createObjectURL(archive);
  try {
    const link = document.createElement("a");
    link.href = url;
    link.download = "templates.zip";
    link.click();
  } finally {
    URL.revokeObjectURL(url);
  }
}
