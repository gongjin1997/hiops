// 统一的错误模型（DESIGN.md 9.4）。服务端的错误信封是 {"error":{"code","message","details"}}；
// 少数旧路径把 error 写成字符串（如登录时 {"error":"…","mfaRequired":true}），这里一并兼容。

export type ErrorKind = "unauthenticated" | "forbidden" | "notFound" | "conflict" | "validation" | "rateLimited" | "server" | "network";

export interface FieldError {
  field: string;
  message: string;
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly details: Record<string, unknown>;
  readonly body: Record<string, unknown>;

  constructor(status: number, message: string, code = "", details: Record<string, unknown> = {}, body: Record<string, unknown> = {}) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.details = details;
    this.body = body;
  }

  get kind(): ErrorKind {
    const s = this.status;
    if (s === 0) return "network";
    if (s === 401) return "unauthenticated";
    if (s === 403) return "forbidden";
    if (s === 404) return "notFound";
    if (s === 409 || s === 412 || s === 428) return "conflict";
    if (s === 400 || s === 422) return "validation";
    if (s === 429 || s === 423) return "rateLimited";
    return "server";
  }

  /** 字段级错误：details.field + message，或 details.fields 数组。 */
  get fieldErrors(): FieldError[] {
    const d = this.details;
    const out: FieldError[] = [];
    if (typeof d.field === "string") out.push({ field: d.field, message: this.message });
    if (Array.isArray(d.fields)) {
      for (const f of d.fields) {
        if (f && typeof f === "object" && typeof (f as FieldError).field === "string") {
          out.push({ field: (f as FieldError).field, message: String((f as FieldError).message ?? this.message) });
        }
      }
    }
    return out;
  }
}

/** 从响应体解析错误。body 可能为空或不是 JSON。 */
export function parseErrorBody(status: number, body: unknown, fallback: string): ApiError {
  if (body && typeof body === "object") {
    const b = body as Record<string, unknown>;
    const e = b.error;
    if (e && typeof e === "object") {
      const eo = e as Record<string, unknown>;
      return new ApiError(
        status,
        typeof eo.message === "string" && eo.message ? eo.message : fallback,
        typeof eo.code === "string" ? eo.code : "",
        eo.details && typeof eo.details === "object" ? (eo.details as Record<string, unknown>) : {},
        b,
      );
    }
    if (typeof e === "string" && e) return new ApiError(status, e, "", {}, b);
    if (typeof b.message === "string" && b.message) return new ApiError(status, b.message, "", {}, b);
  }
  return new ApiError(status, fallback);
}

export const isApiError = (e: unknown): e is ApiError => e instanceof ApiError;

/** 把服务端 422 details.fields 映射到表单字段错误；返回未命中字段或全局兜底文案（G05）。 */
export function applyFormFieldErrors(
  setFields: (fields: Array<{ name: (string | number)[]; errors: string[] }>) => void,
  err: unknown,
): { applied: number; fallbackMessage: string } {
  if (!isApiError(err)) {
    return { applied: 0, fallbackMessage: err instanceof Error ? err.message : "" };
  }
  const fields = err.fieldErrors.filter((f) => f.field);
  if (fields.length === 0) {
    return { applied: 0, fallbackMessage: err.message };
  }
  const byField = new Map<string, string[]>();
  for (const f of fields) {
    const list = byField.get(f.field) ?? [];
    list.push(f.message);
    byField.set(f.field, list);
  }
  const mapped: Array<{ name: (string | number)[]; errors: string[] }> = [];
  for (const [path, messages] of byField.entries()) {
    // Parse paths like "name" or "steps[2].timeout" into AntD NamePath segments.
    const segments: (string | number)[] = [];
    for (const part of path.split(".")) {
      const m = /^([^[\]]+)\[(\d+)\]$/.exec(part);
      if (m) {
        segments.push(m[1], Number(m[2]));
      } else if (part) {
        segments.push(part);
      }
    }
    if (segments.length > 0) {
      mapped.push({ name: segments, errors: messages });
    }
  }
  if (mapped.length > 0) {
    setFields(mapped);
  }
  return { applied: mapped.length, fallbackMessage: err.message };
}
