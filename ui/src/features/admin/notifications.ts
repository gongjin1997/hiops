// 平台通知只在管理、发送、回执和业务候选路由都已注册时读取。
// 旧版的 integrations.notify 由审批汇总产生，不能用来判断是否开放。
import { api, enc, newIdempotencyKey } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { msg } from "@/i18n";
import type { RuntimeSettings } from "./api";
import { notify as N } from "./integrationMessages.json";
import F from "./notificationMessages.json";

const channels = "/system/notification-channels";
const tests = "/system/notification-tests";
const uses = ["alert", "task"] as const;
export type Purpose = (typeof uses)[number];

const methods = ["webhook", "wecom", "dingtalk", "feishu"] as const;
export type ChannelKind = (typeof methods)[number];
export const robotHosts = {
  wecom: "qyapi.weixin.qq.com",
  dingtalk: "oapi.dingtalk.com",
  feishu: "open.feishu.cn",
};

export interface TestResult {
  deniedByPolicy?: boolean;
  retry?: "scheduled" | "exhausted";
  httpStatus?: string;
  providerCode?: string;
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
  kind: ChannelKind;
  enabled: boolean;
  purposes: Purpose[];
  urlHost: string;
  hasUrl: boolean;
  hasSigningSecret: boolean;
  lastTest: TestResult | null;
  updatedAt: string;
}

export interface ChannelList {
  kinds?: ChannelKind[];
  purposes: Purpose[];
  items: Channel[];
}

interface ChannelResponse {
  capabilities?: { kinds?: string[]; purposes?: string[] };
  items: Channel[];
  total: number;
}

export interface Draft {
  kind?: ChannelKind;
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

// 原通用列表可没有 kinds。新服务以本次 capabilities.kinds 为准，不从渠道名称或主机猜类型。
export const availableKinds = (list: ChannelList): ChannelKind[] => list.kinds ?? ["webhook"];

export function requestNumber(value: unknown) {
  return typeof value === "string" && /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(value)
    && !/^(?:hiops_(?:pat|sa)_|eyJ[^.]*\.)/i.test(value) ? value : "";
}

export function errorNumber(error: unknown) {
  return isApiError(error) ? requestNumber(error.details.requestId ?? error.body.requestId) : "";
}

// 不缓存接口的自由文本 message，也不把服务端可能附带的连接参数传给界面。
export function receipt(result: (TestResult & { message?: unknown }) | null, channel: Channel, testId?: string): TestResult | null {
  if (!result || result.channelId !== channel.id || result.revision !== channel.revision ||
    !result.testId || (testId && testId !== result.testId)) return null;
  const { status, createdAt, finishedAt } = result;
  // 重试由服务端调度，页面只识别回执中的固定摘要，不复制原文或自行重发。
  const message = (status === "failed" || status === "pending") && typeof result.message === "string" ? result.message : "";
  const retry: TestResult["retry"] = status === "pending" && message.endsWith(F.scheduled) ? "scheduled"
    : status === "failed" && message.endsWith(F.exhausted) ? "exhausted" : undefined;
  const denied = message.includes(F.policyMarker) && F.deniedMarkers.some(text => message.includes(text));
  const http = /\bHTTP\s+([1-5]\d{2})\b/i.exec(message)?.[1];
  const code = channel.kind === "webhook" ? undefined :
    /(?:错误码|返回码|\berrcode|\bcode)\s*[:：=]?\s*(-?\d{1,10})(?!\d)/i.exec(message)?.[1];
  return {
    testId: result.testId, channelId: channel.id, revision: channel.revision,
    status: ["succeeded", "failed", "pending"].includes(status) ? status : "unknown",
    requestId: requestNumber(result.requestId), createdAt, finishedAt,
    ...(retry && { retry }),
    ...(denied && { deniedByPolicy: true }),
    ...(http && { httpStatus: http }),
    ...(code && { providerCode: code }),
  };
}

export function testSummary(item: Channel, result: TestResult) {
  if (result.status === "succeeded") return N.received;
  if (result.status === "unknown" || (result.status === "pending" && !result.retry)) return N.unknown;
  if (result.deniedByPolicy) {
    const host = item.kind === "webhook" ? item.urlHost : robotHosts[item.kind];
    return host ? F.policy + " " + host : F.invalidPolicy;
  }
  const code = result.providerCode ? F.code + " " + result.providerCode
    : result.httpStatus ? F.http + " " + result.httpStatus : undefined;
  if (result.retry) return (code ?? F.throttled) + F.retrySeparator + F[result.retry];
  if (code) return code;
  return item.kind === "webhook" ? N.failedHint : F.robotFailure;
}

export function readChannels(response: ChannelResponse): ChannelList | null {
  const caps = response?.capabilities;
  const purposes = uses.filter((p) => Array.isArray(caps?.purposes) && caps.purposes.includes(p));
  if (!Array.isArray(caps?.kinds) || !purposes.length) return null;
  const kinds = methods.filter(k => caps.kinds?.includes(k));
  if (!kinds.length) return null;
  if (!Array.isArray(response.items)) throw new Error(N.unavailable);
  const items = response.items.filter((item) => kinds.includes(item.kind)).map((item): Channel => {
    const { id, revision, name, enabled, hasUrl, hasSigningSecret, updatedAt } = item;
    if (!id || !Number.isSafeInteger(revision) || revision < 1 || !name || /:\/\//.test(name)) throw new Error(N.unavailable);
    return {
      id, revision, name, kind: item.kind, enabled, hasUrl, hasSigningSecret: item.kind !== "wecom" && hasSigningSecret, updatedAt,
      purposes: purposes.filter((p) => item.purposes?.includes(p)),
      urlHost: hasUrl && typeof item.urlHost === "string" && /^[\w.:[\]-]+$/.test(item.urlHost) ? item.urlHost : "",
      lastTest: enabled ? receipt(item.lastTest, item) : null,
    };
  });
  return { purposes, items, ...((kinds.length > 1 || kinds[0] !== "webhook") && { kinds }) };
}

export function validAddress(value: string, kind: ChannelKind = "webhook") {
  if (!/^https:\/\/[^/\s]/i.test(value) || /[\s#\\]/.test(value)) return false;
  try {
    const address = new URL(value);
    const authority = value.slice(8).split(/[/?]/, 1)[0].toLowerCase();
    if (!address.hostname || address.username || address.password || authority.includes("@")) return false;
    if (kind === "webhook") return true;
    const host = robotHosts[kind];
    return address.host === host && (authority === host || authority === host + ":443");
  } catch {
    return false;
  }
}

function hostMatches(channel: Channel) {
  if (channel.kind === "webhook") return true;
  return channel.urlHost.toLowerCase().replace(/:443$/, "") === robotHosts[channel.kind];
}

export function draftErrors(draft: Draft, list: ChannelList, original?: Channel) {
  const errors: Partial<Record<keyof Draft, string>> = {};
  const kind = original?.kind ?? draft.kind ?? availableKinds(list)[0];
  if (!availableKinds(list).includes(kind) || (original && draft.kind && draft.kind !== original.kind)) errors.kind = F.choose;
  if (!draft.enabled && original?.enabled) return errors;
  const name = draft.name.trim();
  if (!name || Array.from(name).length > 128 || /:\/\//.test(name)) errors.name = N.nameInvalid;
  else if (list.items.some((c) => c.id !== original?.id && c.name.trim().toLowerCase() === name.toLowerCase())) errors.name = N.duplicate;
  if (!draft.enabled) return errors;
  if (!list.purposes.some((p) => draft.purposes?.includes(p))) errors.purposes = N.purposeRequired;
  const url = draft.url?.trim();
  if (url ? !validAddress(url, kind) : !original?.hasUrl) {
    errors.url = kind === "webhook" ? N.addressInvalid : F.domain + " " + robotHosts[kind];
  } else if (!url && original && !hostMatches(original)) errors.url = F.hostError;
  if (kind !== "wecom") {
    if (url && original?.hasSigningSecret && !draft.signingSecret?.trim()) errors.signingSecret = N.secretRequired;
    if (draft.clearSigningSecret && (url || draft.signingSecret)) errors.clearSigningSecret = N.secretInvalid;
  }
  return errors;
}

export function channelBody(draft: Draft, list: ChannelList, original?: Channel) {
  const kind = original?.kind ?? draft.kind ?? availableKinds(list)[0];
  if (!availableKinds(list).includes(kind) || (original && draft.kind && draft.kind !== kind)) throw new Error(F.choose);
  const signed = kind !== "wecom";
  const disable = original?.enabled && !draft.enabled;
  const url = draft.url?.trim();
  return {
    name: disable ? original.name : draft.name.trim(),
    kind,
    enabled: draft.enabled,
    purposes: draft.enabled ? list.purposes.filter((p) => draft.purposes.includes(p)) : original?.purposes ?? [],
    ...(original && { revision: original.revision }),
    ...(draft.enabled && url && { url }),
    ...(draft.enabled && signed && draft.signingSecret && { signingSecret: draft.signingSecret }),
    ...(draft.enabled && signed && draft.clearSigningSecret && { clearSigningSecret: true }),
  };
}

export function canTest(item: Channel) {
  return item.enabled && item.hasUrl && !!item.urlHost && hostMatches(item) && item.purposes.length > 0;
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
    if (!more || availableKinds(more).join() !== availableKinds(list).join() || more.purposes.join() !== list.purposes.join()) return null;
    for (const item of more.items) byId.set(item.id, item);
  }
  return { ...list, items: Array.from(byId.values()) };
}

export const notifications = {
  routes: async () => registered((await api.get<{ paths?: Paths }>("/openapi.json"))?.paths),
  // 只取有无对外地址，缓存中不保留地址及其余运行参数。
  linkState: async (signal: AbortSignal) => {
    try {
      const data = await api.get<Pick<RuntimeSettings, "externalUrl">>("/system/settings/runtime", { signal });
      if (typeof data?.externalUrl !== "string") return "unknown";
      return data.externalUrl.trim() ? "configured" : "missing";
    } catch (error) {
      return isApiError(error) && error.status === 403 ? "denied" : "unknown";
    }
  },
  list: listChannels,
  save: (id: string | undefined, body: ReturnType<typeof channelBody>, idempotencyKey: string) =>
    id ? api.put<Channel>(`${channels}/${enc(id)}`, body, { idempotencyKey }) : api.post<Channel>(channels, body, { idempotencyKey }),
  send: (item: Channel, idempotencyKey: string, signal: AbortSignal) =>
    api.post<{ testId: string }>(`${channels}/${enc(item.id)}/test`, { revision: item.revision }, { idempotencyKey, signal }),
  result: (testId: string, signal: AbortSignal) => api.get<TestResult>(`${tests}/${enc(testId)}`, { signal }),
};
