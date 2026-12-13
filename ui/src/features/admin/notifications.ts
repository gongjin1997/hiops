// 平台通知只在管理、发送、回执和业务候选路由都已注册时读取。
// 旧版的 integrations.notify 由审批汇总产生，不能用来判断是否开放。
import { api, enc, newIdempotencyKey } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { msg } from "@/i18n";
import { notify as N } from "./integrationMessages.json";

const channels = "/system/notification-channels";
const tests = "/system/notification-tests";
const uses = ["alert", "task"] as const;
export type Purpose = (typeof uses)[number];

export interface TestResult {
  testId: string;
  channelId: string;
  revision: number;
  status: "pending" | "succeeded" | "failed" | "unknown";
  requestId: string;
  createdAt: string;
  finishedAt?: string | null;
}

export interface Channel {
  id: string;
  revision: number;
  name: string;
  kind: "webhook";
  enabled: boolean;
  purposes: Purpose[];
  urlHost: string;
  hasUrl: boolean;
  hasSigningSecret: boolean;
  lastTest: TestResult | null;
  updatedAt: string;
}

export interface ChannelList {
  purposes: Purpose[];
  items: Channel[];
}

interface ChannelResponse {
  capabilities?: { kinds?: string[]; purposes?: string[] };
  items: Channel[];
  total: number;
}

export interface Draft {
  name: string;
  enabled: boolean;
  purposes: Purpose[];
  url?: string;
  signingSecret?: string;
  clearSigningSecret?: boolean;
}

type Paths = Record<string, Record<string, unknown>>;
export function registered(paths?: Paths) {
  if (!paths) return false;
  const routes = new Map(Object.entries(paths).map(([path, ops]) => [path.replace(/\{[^/{}]+\}/g, "{}"), ops]));
  return !!(routes.get(channels)?.get && routes.get(channels)?.post && routes.get(channels + "/{}")?.put &&
    routes.get(channels + "/{}/test")?.post && routes.get(tests + "/{}")?.get &&
    routes.get("/environments/{}/notification-options")?.get);
}

export function requestNumber(value: unknown) {
  return typeof value === "string" && /^[a-zA-Z0-9_-]{1,80}$/.test(value) ? value : "";
}

export function errorNumber(error: unknown) {
  return isApiError(error) ? requestNumber(error.details.requestId ?? error.body.requestId) : "";
}

// 不缓存接口的自由文本 message，也不把服务端可能附带的连接参数传给界面。
export function receipt(result: TestResult | null, channel: Channel, testId?: string): TestResult | null {
  if (!result || result.channelId !== channel.id || result.revision !== channel.revision ||
    !result.testId || (testId && testId !== result.testId)) return null;
  const { status, createdAt, finishedAt } = result;
  return {
    testId: result.testId, channelId: channel.id, revision: channel.revision,
    status: ["succeeded", "failed", "pending"].includes(status) ? status : "unknown",
    requestId: requestNumber(result.requestId), createdAt, finishedAt,
  };
}

export function readChannels(response: ChannelResponse): ChannelList | null {
  const caps = response?.capabilities;
  const purposes = uses.filter((p) => Array.isArray(caps?.purposes) && caps.purposes.includes(p));
  if (!Array.isArray(caps?.kinds) || !caps.kinds.includes("webhook") || !purposes.length) return null;
  if (!Array.isArray(response.items)) throw new Error(N.unavailable);
  const items = response.items.filter((item) => item.kind === "webhook").map((item): Channel => {
    const { id, revision, name, enabled, hasUrl, hasSigningSecret, updatedAt } = item;
    if (!id || !Number.isSafeInteger(revision) || revision < 1 || !name || /:\/\//.test(name)) throw new Error(N.unavailable);
    return {
      id, revision, name, kind: "webhook", enabled, hasUrl, hasSigningSecret, updatedAt,
      purposes: purposes.filter((p) => item.purposes?.includes(p)),
      urlHost: hasUrl && /^[\w.:[\]-]+$/.test(item.urlHost) ? item.urlHost : "",
      lastTest: enabled ? receipt(item.lastTest, item) : null,
    };
  });
  return { purposes, items };
}

export function validAddress(value: string) {
  if (!/^https:\/\/[^/\s]/i.test(value) || /[\s#\\]/.test(value)) return false;
  try {
    const address = new URL(value);
    return !!address.hostname && !address.username && !address.password;
  } catch {
    return false;
  }
}

export function draftErrors(draft: Draft, list: ChannelList, original?: Channel) {
  const errors: Partial<Record<keyof Draft, string>> = {};
  if (!draft.enabled && original?.enabled) return errors;
  const name = draft.name.trim();
  if (!name || Array.from(name).length > 128 || /:\/\//.test(name)) errors.name = N.nameInvalid;
  else if (list.items.some((c) => c.id !== original?.id && c.name.trim().toLowerCase() === name.toLowerCase())) errors.name = N.duplicate;
  if (!draft.enabled) return errors;
  if (!list.purposes.some((p) => draft.purposes?.includes(p))) errors.purposes = N.purposeRequired;
  const url = draft.url?.trim();
  if (url ? !validAddress(url) : !original?.hasUrl) errors.url = N.addressInvalid;
  if (url && original?.hasSigningSecret && !draft.signingSecret?.trim()) errors.signingSecret = N.secretRequired;
  if (draft.clearSigningSecret && (url || draft.signingSecret)) errors.clearSigningSecret = N.secretInvalid;
  return errors;
}

export function channelBody(draft: Draft, list: ChannelList, original?: Channel) {
  const disable = original?.enabled && !draft.enabled;
  const url = draft.url?.trim();
  return {
    name: disable ? original.name : draft.name.trim(),
    kind: "webhook",
    enabled: draft.enabled,
    purposes: draft.enabled ? list.purposes.filter((p) => draft.purposes.includes(p)) : original?.purposes ?? [],
    ...(original && { revision: original.revision }),
    ...(draft.enabled && url && { url }),
    ...(draft.enabled && draft.signingSecret && { signingSecret: draft.signingSecret }),
    ...(draft.enabled && draft.clearSigningSecret && { clearSigningSecret: true }),
  };
}

export function canTest(item: Channel) {
  return item.enabled && item.hasUrl && !!item.urlHost && item.purposes.length > 0;
}

// 只有当汇总和本版回执都通过才显示绿色。单次回执不能盖过其他渠道的失败。
export function summaryStatus(server: string | undefined, items: Channel[], waiting: boolean) {
  if (!server || !Object.hasOwn(msg.admin.common.statusLabels, server)) return;
  const active = items.filter((c) => c.enabled);
  if (!active.length) return "unconfigured";
  if (server === "test_failed" || active.some((c) => c.lastTest?.status === "failed")) return "test_failed";
  if (waiting || active.some((c) => c.lastTest?.status !== "succeeded")) return "configured_untested";
  return server;
}

// 同一抽屉内仅保留最近一次提交，关闭即释放。请求正文不进入 Query 缓存或存储。
export function createSaveIntent() {
  let previous: ReturnType<typeof channelBody> | undefined;
  let key = "";
  return (body: ReturnType<typeof channelBody>) => {
    if (JSON.stringify(previous) !== JSON.stringify(body)) {
      key = newIdempotencyKey();
      previous = body;
    }
    return key;
  };
}

// 默认按更新时间降序，单页上限 200。取齐脱敏数据后再判重、核对回执与汇总。
async function listChannels(signal: AbortSignal) {
  const pageSize = 200;
  const getPage = (page: number) => api.get<ChannelResponse>(channels, { signal, query: { page, pageSize } });
  const first = await getPage(1);
  const list = readChannels(first);
  if (!list) return null;
  const byId = new Map(list.items.map((c) => [c.id, c]));
  for (let page = 2; page <= Math.ceil(first.total / pageSize); page++) {
    const more = readChannels(await getPage(page));
    if (!more) return null;
    for (const item of more.items) byId.set(item.id, item);
  }
  return { purposes: list.purposes, items: Array.from(byId.values()) };
}

export const notifications = {
  routes: async () => registered((await api.get<{ paths?: Paths }>("/openapi.json"))?.paths),
  list: listChannels,
  save: (id: string | undefined, body: ReturnType<typeof channelBody>, idempotencyKey: string) =>
    id ? api.put<Channel>(`${channels}/${enc(id)}`, body, { idempotencyKey }) : api.post<Channel>(channels, body, { idempotencyKey }),
  send: (item: Channel, idempotencyKey: string, signal: AbortSignal) =>
    api.post<{ testId: string }>(`${channels}/${enc(item.id)}/test`, { revision: item.revision }, { idempotencyKey, signal }),
  result: (testId: string, signal: AbortSignal) => api.get<TestResult>(`${tests}/${enc(testId)}`, { signal }),
};
