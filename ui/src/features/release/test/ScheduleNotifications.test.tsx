import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { SchedulesPage } from "../pages/SchedulesPage";

const schedule = {
  id: "weekly", ownerId: "owner", name: "每周核对", revision: 27, templateName: "巡检", kind: "weekly",
  timezone: "Asia/Tokyo", localStart: "2032-01-05T00:15", state: "active", nextRunAt: "2032-01-04T15:15:00Z",
};
const original = { revision: 3, channelIds: ["results"], events: ["succeeded"] };
const root = "/api/v1/environments/sample/";
const path = root + "schedules/weekly/notification-binding";
const options = root + "notification-options?purpose=task";
const channel = { id: "results", name: "结果通知", kind: "webhook", available: true, enabled: true };

function mount(reply: (method: string) => Response, user = "owner", write = true) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(authKeys.me, { user: { id: user, isAdmin: user === "platform" } });
  client.setQueryData(envKeys.list, [{ id: "sample", role: user === "admin" ? "admin" : "operator" }]);
  client.setQueryData(authKeys.navigation("sample"), { permissions: ["flow.workflow:read", ...(write ? ["flow.schedule:write"] : [])] });
  client.setQueryData(authKeys.bootstrap, { site: { timezone: "Asia/Tokyo" } });
  const writes: { key: string | null; body: unknown }[] = [];
  const requests = vi.fn(async (url: string, init: RequestInit) => {
    if (url === root + "schedules") return Response.json([schedule]);
    if (url === options) return Response.json({ items: [channel] });
    if (url !== path) throw new Error(url);
    if (init.method === "PUT") writes.push({ key: new Headers(init.headers).get("Idempotency-Key"), body: JSON.parse(String(init.body)) });
    return reply(init.method ?? "");
  });
  vi.stubGlobal("fetch", requests);
  const router = createMemoryRouter([{ path: "/:env", element: <SchedulesPage /> }], { initialEntries: ["/sample"] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}><App>
    <QueryClientProvider client={client}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider>
  </App></ConfigProvider>);
  return { writes, requests };
}

async function open() {
  await screen.findByText("每周一 00:15");
  await waitFor(() => expect(screen.queryByText("正在读取通知渠道…")).toBeNull());
  const more = screen.queryByText("更多");
  if (more) fireEvent.click(more);
  fireEvent.click(await screen.findByText("通知设置"));
  return within(await screen.findByRole("dialog"));
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it.each([
  ["owner", false, false], ["peer", true, false], ["admin", true, true], ["platform", true, true],
] as const)("按任务所有权及权限显示保存入口 %s", async (user, writable, allowed) => {
  const { writes } = mount(() => Response.json(original), user, writable);
  const d = await open();
  await d.findAllByText("结果通知");
  expect(!!d.queryByRole("combobox")).toBe(allowed);
  expect(!!d.queryByText("保存")).toBe(allowed);
  expect(!!d.queryByText("解除绑定")).toBe(allowed);
  expect(d.queryByText("告警触发")).toBeNull();
  expect(writes).toHaveLength(0);
});

it("冲突重读版本 4，不套用模板修订 27，保留双事件草稿，取消覆盖不写入", async () => {
  const live = { revision: 4, channelIds: [], events: [] };
  const updated = { ...original, revision: 5, events: ["failed", "succeeded"] };
  const replies = [Response.json(original), new Response(null, { status: 409 }), Response.json(live), Response.json(updated), Response.json(updated)];
  const { writes, requests } = mount(() => replies.shift()!);
  const d = await open();
  fireEvent.click(await d.findByText("执行失败"));
  fireEvent.click(d.getByText("保存"));
  await d.findByText("数据已被其他人修改");
  expect(d.getByText("尚未绑定通知渠道")).toBeTruthy();
  expect(d.getAllByRole("checkbox", { checked: true })).toHaveLength(2);
  fireEvent.click(d.getByText("覆盖保存"));
  const cancel = within((await screen.findAllByRole("dialog")).at(-1)!);
  fireEvent.click(cancel.getByText("取消"));
  await waitFor(() => expect(screen.getAllByRole("dialog")).toHaveLength(1));
  expect(writes).toHaveLength(1);
  fireEvent.click(d.getByText("覆盖保存"));
  fireEvent.click((await screen.findAllByText("覆盖保存")).at(-1)!);
  await d.findByText("通知设置已保存");
  expect(writes.map((w) => w.body)).toEqual([3, 4].map((revision) => ({ ...original, revision, events: ["succeeded", "failed"] })));
  expect(writes.every((w) => !!w.key)).toBe(true);
  expect(writes[0].key).not.toBe(writes[1].key);
  expect(requests.mock.calls.filter(([url]) => url === path).map(([, init]) => init.method)).toEqual(["GET", "PUT", "GET", "PUT", "GET"]);
});

it("网络中断时原意图复用幂等键，缺少回执不报成功，编辑后提交生成新键", async () => {
  let tries = 0;
  const { writes } = mount((method) => {
    if (method === "GET") return Response.json(original);
    if (++tries === 1) throw new TypeError("offline");
    if (tries === 2) return new Response(null, { status: 204 });
    return Response.json({ error: { message: "sensitive-marker" } }, { status: 403 });
  });
  const d = await open();
  fireEvent.click(await d.findByText("执行失败"));
  fireEvent.click(d.getByText("保存"));
  await d.findByText(/通知设置保存失败/);
  fireEvent.click(d.getByText("保存"));
  await d.findByText(/未能确认保存结果/);
  expect(d.queryByText("通知设置已保存")).toBeNull();
  expect(writes[0]).toEqual(writes[1]);
  fireEvent.click(d.getByText("执行成功"));
  fireEvent.click(d.getByText("保存"));
  await d.findByText(/没有权限查看/);
  expect(writes[2].key).not.toBe(writes[0].key);
  expect(d.queryByText("结果通知")).toBeNull();
  expect(d.queryByText("sensitive-marker")).toBeNull();
  expect(d.queryByText("保存")).toBeNull();
});

it("绑定读取被拒绝时不开放写入口或显示候选值", async () => {
  const { requests, writes } = mount(() => new Response(null, { status: 403 }));
  const d = await open();
  await d.findByText(/没有权限查看/);
  expect(d.queryByText("保存")).toBeNull();
  expect(d.queryByText("结果通知")).toBeNull();
  expect(requests.mock.calls.some(([url]) => url === options)).toBe(true);
  expect(writes).toHaveLength(0);
});

it("冲突后重读失败不允许覆盖，重试成功才显示当前值和草稿", async () => {
  const replies = [
    Response.json(original), new Response(null, { status: 409 }), new Response(null, { status: 503 }),
    Response.json({ revision: 4, events: [], channelIds: [] }),
  ];
  const { writes } = mount(() => replies.shift()!);
  const d = await open();
  fireEvent.click(await d.findByText("执行失败"));
  fireEvent.click(d.getByText("保存"));
  await d.findByText(/通知设置读取失败/);
  expect(d.queryByText("覆盖保存")).toBeNull();
  fireEvent.click(d.getByText("重试"));
  await d.findByText("尚未绑定通知渠道");
  expect(d.getAllByRole("checkbox", { checked: true })).toHaveLength(2);
  expect(d.getByText("覆盖保存")).toBeTruthy();
  expect(writes).toHaveLength(1);
});
