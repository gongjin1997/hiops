import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../routes";
import { ConfirmProvider } from "@/foundation";

const main = { id: "a", name: "甲环境", class: "production", role: "viewer" };
const other = { id: "b", name: "乙环境", class: "development", role: "viewer" };
const empty = () => Response.json({ items: [], total: 0 });
const action = () => screen.queryByRole("button", { name: "切换环境" });

function mount({ query = "", environments = [main, other], read = true, enroll = false, hosts = empty }:
  { query?: string; environments?: typeof main[]; read?: boolean; enroll?: boolean; hosts?: () => Response | Promise<Response> } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, environments);
  for (const id of ["a", "b"]) client.setQueryData(authKeys.navigation(id), { permissions: [...(read ? ["cmdb.asset:read"] : []), ...(enroll ? ["node.agent:write"] : [])] });
  const requests: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const path = new URL(url, "http://local").pathname;
    requests.push([init.method, path, init.body].filter(Boolean).join(" "));
    if (path === "/api/v1/environments") return Response.json(environments);
    if (path.endsWith("/cmdb/topology")) return Response.json({ items: [{ id: "p", name: "测试业务", level: "business" }], total: 1 });
    if (path.endsWith("/hosts")) return hosts();
    if (path.endsWith("/incidents")) return Response.json([]);
    return Response.json({});
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/assets/*", element: <Component /> }],
    { initialEntries: ["/console/env/a/assets/hosts" + query] });
  render(<ConfigProvider theme={{ token: { motion: false } }}><App>
    <QueryClientProvider client={client}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider>
  </App></ConfigProvider>);
  return { client, requests, router };
}

beforeEach(() => {
  const get = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => get(el));
});
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it.each(["表格视图", "蜂窝视图"])("%s 说明当前环境，只提供授权目标，选择前不读取目标资源", async view => {
  const { requests, router } = mount();
  fireEvent.click(await screen.findByText(view));
  await screen.findByText(/当前环境为「甲环境」/);
  expect(screen.queryByText(/乙环境/)).toBeNull();
  const button = screen.getByRole("button", { name: "切换环境" });
  fireEvent.click(button);
  const item = await screen.findByRole("menuitem", { name: "乙环境" });
  expect(screen.getAllByRole("menuitem")).toHaveLength(1);
  expect(requests.some(r => r.includes("/b/") || !r.startsWith("GET "))).toBe(false);
  fireEvent.click(item);
  await waitFor(() => expect(router.state.location.pathname).toBe("/console/env/b/assets/hosts"));
  expect(requests.filter(r => !r.startsWith("GET "))).toEqual(['POST /api/v1/session/environment {"environmentId":"b"}']);
  expect(await screen.findByText(/当前环境为「乙环境」/)).toBeTruthy();
});

it("只剩当前环境时撤掉入口，授权范围缺少当前环境也不列出其他项", async () => {
  const { client, requests } = mount();
  await screen.findByText(/当前环境为「甲环境」/);
  expect(action()).toBeTruthy();
  await act(async () => { client.setQueryData(envKeys.list, [main]); });
  await screen.findByText(/目前只有这一个环境/);
  expect(action()).toBeNull();
  await act(async () => { client.setQueryData(envKeys.list, [other]); });
  await screen.findByText(/这里只显示当前环境的主机/);
  expect(action()).toBeNull();
  expect(requests.some(r => r.includes("/b/") || !r.startsWith("GET "))).toBe(false);
});

it("能接入主机的人在空态上直接接入，不再先添加主机", async () => {
  mount({ enroll: true });
  await screen.findByText(/接入主机后，机器会自动登记到这里/);
  expect(action()).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "接入主机" }));
  await screen.findByRole("dialog", { name: "接入主机" });
  expect(screen.getByLabelText("主机名")).toBeTruthy();
});

it.each([
  ["?q=no", "未找到匹配的主机"],
  ["?node=biz%3Ap&treeEnv=a", "这个节点下还没有主机"],
  ["?tree=resource&treeEnv=a", "没有权限查看"],
])("局部结果 %s 不展示全环境空态", async (query, title) => {
  mount({ query });
  await screen.findByText(title);
  expect(screen.queryByText("还没有主机")).toBeNull();
  expect(action()).toBeNull();
});

it("未授予主机读取权限时不查询主机", async () => {
  const { requests } = mount({ read: false });
  await screen.findByText("没有权限访问此页面");
  expect(requests.some(r => r.includes("/hosts"))).toBe(false);
  expect(action()).toBeNull();
});

it("主机请求被拒绝时显示权限提示", async () => {
  mount({ hosts: () => Response.json({ error: { code: "FORBIDDEN", message: "无权读取" } }, { status: 403 }) });
  await screen.findByText("没有权限查看");
  expect(action()).toBeNull();
  expect(screen.queryByText("还没有主机")).toBeNull();
});

it.each([
  () => Response.json({ error: { code: "ERROR", message: "暂不可用" } }, { status: 400 }),
  () => Response.json({ items: [], total: 3 }),
  () => Response.json({ total: 0 }),
])("读取失败或响应不完整时可重试，成功后才显示空态", async failure => {
  const hosts = vi.fn(empty).mockImplementationOnce(failure);
  mount({ hosts });
  await screen.findByText("读取失败");
  expect(action()).toBeNull();
  fireEvent.click(screen.getByText("重试"));
  await screen.findByText(/当前环境为「甲环境」/);
  expect(hosts).toHaveBeenCalledTimes(2);
});

it("读取中不提前展示空态，跨环境迟回不替换当前环境", async () => {
  let release!: (response: Response) => void;
  const pending = new Promise<Response>(resolve => { release = resolve; });
  const hosts = vi.fn<() => Response | Promise<Response>>(empty).mockReturnValueOnce(pending);
  const { router } = mount({ hosts });
  await waitFor(() => expect(hosts).toHaveBeenCalledTimes(1));
  expect(screen.queryByText("还没有主机")).toBeNull();
  expect(action()).toBeNull();
  await act(() => router.navigate("/console/env/b/assets/hosts"));
  await screen.findByText(/当前环境为「乙环境」/);
  await act(async () => { release(Response.json({ items: [{ id: "old", hostName: "旧主机" }] })); });
  expect(screen.getByText(/当前环境为「乙环境」/)).toBeTruthy();
  expect(screen.queryByText("旧主机")).toBeNull();
});
