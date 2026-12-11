// 统一 /api/v1 请求客户端（DESIGN.md 9.4；严禁业务页面直接调用 fetch）。

export function readCSRFCookie() {
  if (typeof document === "undefined") return "";
  const match = document.cookie.match(/(?:^|;\s*)hiops_csrf=([^;]+)/);
  return match ? decodeURIComponent(match[1]) : "";
}

export function createIdempotencyKey(prefix = "hiops") {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return `${prefix}-${crypto.randomUUID()}`;
  }
  return `${prefix}-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
}

export function extractErrorMessage(data, fallback) {
  if (data && typeof data === "object") {
    if (data.error && typeof data.error === "object" && data.error.message) {
      return String(data.error.message);
    }
    if (typeof data.error === "string" && data.error) return data.error;
    if (typeof data.message === "string" && data.message) return data.message;
    if (typeof data.msg === "string" && data.msg) return data.msg;
  }
  return fallback;
}

export class ApiError extends Error {
  constructor(message, { status = 0, code = "", details = null, raw = null } = {}) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.details = details;
    this.raw = raw;
  }
}

export function envPath(envId, suffix = "") {
  const safe = encodeURIComponent(envId || "main");
  const clean = suffix.startsWith("/") ? suffix : suffix ? `/${suffix}` : "";
  return `/environments/${safe}${clean}`;
}

export function buildQueryString(params) {
  if (!params) return "";
  const sp = new URLSearchParams();
  Object.entries(params).forEach(([k, v]) => {
    if (v === undefined || v === null || v === "") return;
    sp.set(k, String(v));
  });
  const s = sp.toString();
  return s ? `?${s}` : "";
}

export async function apiRequest(path, options = {}) {
  const {
    method = "GET",
    body,
    query,
    headers: customHeaders = {},
    idempotent = false,
    idempotencyKey,
    signal,
    rawResponse = false,
  } = options;

  const upper = method.toUpperCase();
  const headers = { ...customHeaders };
  if (upper !== "GET" && upper !== "HEAD" && upper !== "OPTIONS") {
    const csrf = readCSRFCookie();
    if (csrf && !headers["X-CSRF-Token"]) {
      headers["X-CSRF-Token"] = csrf;
    }
    if (idempotencyKey) {
      headers["Idempotency-Key"] = idempotencyKey;
    } else if (idempotent) {
      headers["Idempotency-Key"] = createIdempotencyKey();
    }
  }

  let payload = body;
  if (body !== undefined && body !== null && !(body instanceof FormData) && !(body instanceof Blob) && typeof body !== "string") {
    payload = JSON.stringify(body);
    if (!headers["Content-Type"]) {
      headers["Content-Type"] = "application/json";
    }
  }

  const fullPath = path.startsWith("/api/v1") ? path : `/api/v1${path.startsWith("/") ? path : `/${path}`}`;
  const url = `${fullPath}${buildQueryString(query)}`;
  const res = await fetch(url, {
    method: upper,
    credentials: "same-origin",
    headers,
    body: payload,
    signal,
  });

  if (rawResponse) {
    if (!res.ok) {
      const errData = await res.json().catch(() => ({}));
      throw new ApiError(extractErrorMessage(errData, `请求失败（${res.status}）`), {
        status: res.status,
        code: errData?.error?.code || "",
        details: errData?.error?.details || null,
        raw: errData,
      });
    }
    return res;
  }

  if (res.status === 204) return null;
  const ct = res.headers.get("content-type") || "";
  const data = ct.includes("application/json")
    ? await res.json().catch(() => ({}))
    : await res.text().catch(() => "");

  if (!res.ok) {
    const msg = typeof data === "object"
      ? extractErrorMessage(data, `请求失败（${res.status}）`)
      : data || `请求失败（${res.status}）`;
    throw new ApiError(msg, {
      status: res.status,
      code: data?.error?.code || "",
      details: data?.error?.details || null,
      raw: data,
    });
  }
  return data;
}

export const api = {
  get: (path, opts) => apiRequest(path, { ...opts, method: "GET" }),
  post: (path, body, opts) => apiRequest(path, { ...opts, method: "POST", body }),
  put: (path, body, opts) => apiRequest(path, { ...opts, method: "PUT", body }),
  patch: (path, body, opts) => apiRequest(path, { ...opts, method: "PATCH", body }),
  del: (path, opts) => apiRequest(path, { ...opts, method: "DELETE" }),
  downloadUrl: (path, query) => {
    const fullPath = path.startsWith("/api/v1") ? path : `/api/v1${path.startsWith("/") ? path : `/${path}`}`;
    return `${fullPath}${buildQueryString(query)}`;
  },
};
