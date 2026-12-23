// 和平台说话只走这里。出错时抛 ApiError，message 就是能直接给用户看的话。

export class ApiError extends Error {
  /** field 指到表单里的哪一项，例如 params.PORT；code 是要程序区分的情况。 */
  constructor(message: string, readonly status: number, readonly field = "", readonly code = "") {
    super(message);
  }
}

let onSignedOut = () => {};
/** 登录过期时做什么，由外壳设定。 */
export const whenSignedOut = (f: () => void) => { onSignedOut = f; };

async function read<T>(res: Response): Promise<T> {
  const text = await res.text();
  let body: unknown = null;
  try { body = JSON.parse(text); } catch { /* 不是 JSON，多半是平台前面的代理返回的错误页 */ }
  if (res.ok) return body as T;
  const e = body as { error?: string; field?: string; code?: string } | null;
  if (res.status === 401) onSignedOut();
  throw new ApiError(e?.error ?? `平台返回 ${res.status}，请稍后重试`, res.status, e?.field, e?.code);
}

async function send<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  let res: Response;
  try {
    res = await fetch("/api" + path, {
      method, signal,
      headers: { "X-Hiops": "1", ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch (e) {
    if (signal?.aborted) throw e;
    throw new ApiError("连不上平台，检查网络后重试", 0);
  }
  return read<T>(res);
}

export const api = {
  get: <T>(path: string, signal?: AbortSignal) => send<T>("GET", path, undefined, signal),
  post: <T = unknown>(path: string, body: unknown = {}) => send<T>("POST", path, body),
  put: <T = unknown>(path: string, body: unknown) => send<T>("PUT", path, body),
  delete: <T = unknown>(path: string) => send<T>("DELETE", path),
};

/** 上传一个文件，边传边报进度（0 到 1）。fetch 报不了上传进度，所以用 XMLHttpRequest。 */
export function upload<T>(path: string, file: File, onProgress: (part: number) => void, signal: AbortSignal): Promise<T> {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open("POST", "/api" + path);
    x.setRequestHeader("X-Hiops", "1");
    x.upload.onprogress = (e) => onProgress(e.total ? e.loaded / e.total : 0);
    x.onload = () => read<T>(new Response(x.responseText, { status: x.status })).then(resolve, reject);
    x.onerror = () => reject(new ApiError("上传中断了，检查网络后重试", 0));
    x.onabort = () => reject(new ApiError("已取消", 0, "", "aborted"));
    signal.addEventListener("abort", () => x.abort());
    x.send(file);
  });
}

export const errorText = (e: unknown): string => (e instanceof Error ? e.message : String(e));
