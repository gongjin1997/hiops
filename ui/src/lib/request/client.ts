// 接口调用封装（DESIGN.md 9.4）：页面 → features/*/api.ts → 这里 → fetch。
// 只调用 /api/v1；自动带 same-origin Cookie 和 CSRF 请求头；把错误统一成 ApiError。
import { msg } from "@/i18n";
import { ApiError, parseErrorBody } from "./errors";

export const API_BASE = "/api/v1";
export const PERM_VERSION_HEADER = "X-HiOPS-Perm-Version";
export const AUTHZ_SYNC_CHANNEL = "hiops-authz-sync";
const CSRF_COOKIE = "hiops_csrf";
const CSRF_HEADER = "X-CSRF-Token";

export interface AuthzSyncMessage {
  type: "authz-changed" | "session-ended";
  version?: string;
}

/** 退出登录或重新登录后通知同源其他标签页立即核对会话与权限，避免跨标签沿用旧账号缓存。 */
export function broadcastAuthzSync(type: AuthzSyncMessage["type"], version?: string): void {
  if (typeof BroadcastChannel === "undefined") return;
  try {
    const ch = new BroadcastChannel(AUTHZ_SYNC_CHANNEL);
    ch.postMessage({ type, version } satisfies AuthzSyncMessage);
    ch.close();
  } catch {
    // 忽略不支持或已关闭通道时的异常
  }
}

export type Query = Record<string, string | number | boolean | null | undefined | readonly (string | number)[]>;

export interface RequestOptions {
  query?: Query;
  body?: unknown;
  headers?: Record<string, string>;
  signal?: AbortSignal;
  /** 会产生执行的动作必须带幂等键（9.4 第 7 条）。 */
  idempotencyKey?: string;
  /**
   * 自动幂等键（U-04）：同一方法、地址和请求体在还没收到任何响应时（断网、超时后用户再点一次）
   * 复用同一个键，服务端据此只受理一次；收到响应后下一次提交换新键。传了 idempotencyKey 时以它为准。
   */
  idempotent?: boolean;
  ifMatch?: string;
  ifNoneMatch?: string;
  /** 登录、退出等接口自己处理 401，不跳转登录页。 */
  skipAuthRedirect?: boolean;
  /** 仅显式指定时校验成功状态，避免把已受理当作已完成。 */
  expectedStatus?: number;
  /** 返回原始文本而不是 JSON。 */
  responseType?: "json" | "text" | "blob";
}

type UnauthenticatedHandler = (err: ApiError) => void;
let onUnauthenticated: UnauthenticatedHandler | null = null;

/** 外壳在启动时注册：会话失效时跳到登录页并带返回地址。 */
export function setUnauthenticatedHandler(fn: UnauthenticatedHandler | null): void {
  onUnauthenticated = fn;
}

export type AuthzSignal =
  | { kind: "version"; version: string }
  | { kind: "denied"; status: 403 | 404; path: string };

type AuthzSignalHandler = (signal: AuthzSignal) => void;
let onAuthzSignal: AuthzSignalHandler | null = null;
let lastPermVersion = "";

/** 外壳在启动时注册：收到服务端新权限版本头或 403/环境 404 时立即刷新权限与导航。 */
export function setAuthzSignalHandler(fn: AuthzSignalHandler | null): void {
  onAuthzSignal = fn;
}

export function getLastPermVersion(): string {
  return lastPermVersion;
}

export function resetLastPermVersion(): void {
  lastPermVersion = "";
}

/** 环境作用域接口在失去环境成员资格时按防枚举契约返回 404，需要触发权限重校验。 */
export function isEnvScopedApiPath(path: string): boolean {
  return /^\/(?:environments|projects|system\/environments)\/[^/]+(?:\/|$)/.test(path);
}

function observePermVersion(res: Response): string | null {
  const version = res.headers.get(PERM_VERSION_HEADER);
  if (version) {
    lastPermVersion = version;
    if (onAuthzSignal) onAuthzSignal({ kind: "version", version });
  }
  return version;
}

export interface AuthzProbeResult {
  status: number;
  version: string | null;
}

/** 静默探针：只读取服务端权限版本头，版本未变时不触碰页面缓存，避免合法页面失焦或丢输入。 */
export async function probeAuthzVersion(signal?: AbortSignal): Promise<AuthzProbeResult | null> {
  try {
    const res = await fetch(apiUrl("/me"), {
      method: "GET",
      credentials: "same-origin",
      headers: { Accept: "application/json", "Cache-Control": "no-store" },
      signal,
    });
    const version = res.headers.get(PERM_VERSION_HEADER);
    if (version) lastPermVersion = version;
    if (res.status === 401 && onUnauthenticated) {
      onUnauthenticated(new ApiError(401, msg.common.errors.sessionEnded));
    }
    void res.body?.cancel().catch(() => undefined);
    return { status: res.status, version };
  } catch {
    return null;
  }
}

export function readCookie(name: string): string {
  const prefix = `${name}=`;
  for (const part of document.cookie.split(";")) {
    const p = part.trim();
    if (p.startsWith(prefix)) return decodeURIComponent(p.slice(prefix.length));
  }
  return "";
}

export function buildQuery(query?: Query): string {
  if (!query) return "";
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v === undefined || v === null || v === "") continue;
    if (Array.isArray(v)) {
      for (const item of v) sp.append(k, String(item));
    } else {
      sp.set(k, String(v));
    }
  }
  const s = sp.toString();
  return s ? `?${s}` : "";
}

/** 接口地址（下载、新窗口打开时用）。路径里的每一段由调用方负责编码（用 enc）。 */
export const apiUrl = (path: string, query?: Query): string => `${API_BASE}${path}${buildQuery(query)}`;

/** 路径段编码：环境 ID、对象 ID 进出地址时做 URL 编码（2.8 第 5 条）。 */
export const enc = (segment: string | number): string => encodeURIComponent(String(segment));

/** 新的幂等键：同一次用户意图（包括网络中断后的重试）复用同一个键。 */
export function newIdempotencyKey(): string {
  if (typeof crypto !== "undefined" && "randomUUID" in crypto) return crypto.randomUUID();
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
}

// 还没收到响应的写请求：指纹 -> 幂等键。
const pendingIntents = new Map<string, string>();
const MAX_PENDING_INTENTS = 64;

function intentOf(method: string, path: string, opts: RequestOptions): { fingerprint: string; key: string } | null {
  if (!opts.idempotent) return null;
  // 文件等二进制正文无法比对内容，每次提交单独一个键。
  if (opts.body !== undefined && isBodyInit(opts.body)) return { fingerprint: "", key: newIdempotencyKey() };
  let encoded: string;
  try {
    encoded = opts.body === undefined ? "" : JSON.stringify(opts.body);
  } catch {
    return { fingerprint: "", key: newIdempotencyKey() };
  }
  const fingerprint = `${method} ${path}${buildQuery(opts.query)} ${encoded}`;
  let key = pendingIntents.get(fingerprint);
  if (!key) {
    if (pendingIntents.size >= MAX_PENDING_INTENTS) {
      const oldest = pendingIntents.keys().next().value;
      if (oldest !== undefined) pendingIntents.delete(oldest);
    }
    key = newIdempotencyKey();
    pendingIntents.set(fingerprint, key);
  }
  return { fingerprint, key };
}

const isBodyInit = (b: unknown): b is FormData | Blob | ArrayBuffer | URLSearchParams =>
  (typeof FormData !== "undefined" && b instanceof FormData) ||
  (typeof Blob !== "undefined" && b instanceof Blob) ||
  b instanceof ArrayBuffer ||
  (typeof URLSearchParams !== "undefined" && b instanceof URLSearchParams);

// 组装请求头（CSRF、幂等键、条件请求）并发出请求；只把“没收到响应”统一成 ApiError(0)。
async function send(method: string, path: string, opts: RequestOptions): Promise<Response> {
  const headers: Record<string, string> = { Accept: "application/json", ...opts.headers };
  let body: BodyInit | undefined;
  if (opts.body !== undefined) {
    if (isBodyInit(opts.body)) {
      body = opts.body as BodyInit;
    } else {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(opts.body);
    }
  }
  if (method !== "GET" && method !== "HEAD") {
    const csrf = readCookie(CSRF_COOKIE);
    if (csrf) headers[CSRF_HEADER] = csrf;
  }
  const intent = opts.idempotencyKey ? null : intentOf(method, path, opts);
  const idemKey = opts.idempotencyKey ?? intent?.key;
  if (idemKey) headers["Idempotency-Key"] = idemKey;
  if (opts.ifMatch) headers["If-Match"] = opts.ifMatch;
  if (opts.ifNoneMatch) headers["If-None-Match"] = opts.ifNoneMatch;

  try {
    const res = await fetch(apiUrl(path, opts.query), {
      method,
      headers,
      body,
      credentials: "same-origin",
      signal: opts.signal,
    });
    // 服务端已给出结果（成功或失败），这次意图到此结束；没收到响应时保留键，供重试复用。
    if (intent) pendingIntents.delete(intent.fingerprint);
    return res;
  } catch (e) {
    if (e instanceof DOMException && e.name === "AbortError") throw e;
    throw new ApiError(0, msg.common.errors.network);
  }
}

export async function request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
  const upper = method.toUpperCase();
  const res = await send(upper, path, opts);
  observePermVersion(res);

  if (!res.ok) {
    let parsed: unknown = null;
    try {
      const text = await res.text();
      parsed = text ? JSON.parse(text) : null;
    } catch {
      parsed = null;
    }
    const err = parseErrorBody(res.status, parsed, msg.common.errors.operationFailed(res.status));
    if (res.status === 401 && !opts.skipAuthRedirect && onUnauthenticated) onUnauthenticated(err);
    if (onAuthzSignal && (res.status === 403 || (res.status === 404 && isEnvScopedApiPath(path)))) {
      onAuthzSignal({ kind: "denied", status: res.status as 403 | 404, path });
    }
    throw err;
  }

  if (opts.expectedStatus !== undefined && res.status !== opts.expectedStatus) {
    // 不读取或转发未经确认的正文。调用方需提示核对，不能重放写入。
    void res.body?.cancel().catch(() => undefined);
    throw new ApiError(res.status, "", "UNEXPECTED_SUCCESS_STATUS");
  }

  if (res.status === 204 || upper === "HEAD") return undefined as T;
  if (opts.responseType === "blob") return (await res.blob()) as T;
  const text = await res.text();
  if (opts.responseType === "text") return text as T;
  if (!text) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return text as T;
  }
}

/** 原样的响应：状态码、响应头和正文文本。 */
export interface RawResponse {
  status: number;
  headers: Headers;
  text: string;
}

/**
 * 原样读响应（接口试调用）：任何 HTTP 状态码都返回，不当成错误抛出，也不因 401 跳登录页。
 * 没收到完整的响应（断网，或正文读到一半连接断了）时抛 ApiError(0)。
 */
export async function requestRaw(method: string, path: string, opts: Omit<RequestOptions, "expectedStatus" | "responseType" | "skipAuthRedirect"> = {}): Promise<RawResponse> {
  const upper = method.toUpperCase();
  const res = await send(upper, path, opts);
  let text = "";
  if (upper !== "HEAD") {
    try {
      text = await res.text();
    } catch (e) {
      if (e instanceof DOMException && e.name === "AbortError") throw e;
      throw new ApiError(0, msg.common.errors.network);
    }
  }
  return { status: res.status, headers: res.headers, text };
}

/**
 * 给选项加上请求体（U-05）。用原型链而不是展开：展开会在调用时就读取 getter，
 * 像 `get skipAuthRedirect()` 这样要等响应回来时才判断的选项会被定死。
 */
function withBody(opts: RequestOptions | undefined, body: unknown): RequestOptions {
  const out = Object.create(opts ?? null) as RequestOptions;
  Object.defineProperty(out, "body", { value: body, enumerable: true });
  return out;
}

export const api = {
  get: <T>(path: string, opts?: RequestOptions) => request<T>("GET", path, opts),
  post: <T>(path: string, body?: unknown, opts?: RequestOptions) => request<T>("POST", path, withBody(opts, body)),
  put: <T>(path: string, body?: unknown, opts?: RequestOptions) => request<T>("PUT", path, withBody(opts, body)),
  patch: <T>(path: string, body?: unknown, opts?: RequestOptions) => request<T>("PATCH", path, withBody(opts, body)),
  delete: <T>(path: string, opts?: RequestOptions) => request<T>("DELETE", path, opts),
};

/** 分页列表 { items, total, page, pageSize }。 */
export interface Page<T> {
  items: T[];
  total: number;
  page: number;
  pageSize: number;
}

/** 游标列表 { items, next }，按时间增长的数据用（审计、执行记录、调用记录）。 */
export interface CursorPage<T> {
  items: T[];
  next?: string;
}

/** 有的接口直接返回数组，有的返回 { items }：统一成数组。 */
export function itemsOf<T>(data: T[] | { items?: T[] | null } | null | undefined): T[] {
  if (!data) return [];
  if (Array.isArray(data)) return data;
  return data.items ?? [];
}
