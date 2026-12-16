import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { VersionDistribution } from "../VersionDistribution";
import L from "../messages.json";

const read = "observe.metric:read";
const system = "system.environment:read";
const home = (env: string) => "/console/env/" + env + "/home";
const business = (env: string) => "GET /api/v1/environments/" + env + "/metrics/business";
const global = "GET /api/v1/system/metrics/business";
const nav = (env: string) => "GET /api/v1/me/navigation?environment=" + env;
const access = (environmentId: string, permissions: string[], platformPermissions: string[] = []) =>
  ({ environmentId, permissions, platformPermissions });
const user = (subjectType = "user") => ({ user: { subjectType, id: "u1" } });
const row = (envId: string, serviceName = "web") => ({
  envId, product: "demo", serviceName, version: "2.1", targetKind: "container", instanceCount: 2, totalReplicas: 5,
});
const reply = (envId: string, ...rows: object[]) => Response.json({ envId, versionDistribution: rows });

function mount(respond: (request: string) => Response | Promise<Response>, perms = [read], platform: string[] = []) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, user());
  client.setQueryData(envKeys.list, [{ id: "a", name: "甲区" }, { id: "b", name: "乙区" }]);
  client.setQueryData(authKeys.navigation("a"), access("a", perms, platform));
  client.setQueryData(authKeys.navigation("b"), access("b", [read]));
  const calls: string[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const call = init.method + " " + url;
    calls.push(call);
    return respond(call);
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/home", element:
    <VersionDistribution><span>dashboard</span></VersionDistribution> }], { initialEntries: [home("a")] });
  render(<ConfigProvider theme={{ token: { motion: false } }}><App>
    <QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>
  </App></ConfigProvider>);
  return { client, calls, router };
}
const open = (name: string) => fireEvent.click(screen.getByRole("tab", { name }));
const link = () => screen.queryByRole("link", { name: L.detail });
beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("环境指标只读一次，目标、版本、实例和副本分列，缺值不补零，排除异属", async () => {
  const { calls } = mount(() => reply("a", row("a"), { ...row("a"), targetKind: "host", totalReplicas: null, instanceCount: 0 },
    row("b", "foreign"), { ...row("a", "missing"), version: "", instanceCount: -1, totalReplicas: 1.5 }));
  open(L.local);
  await screen.findByText("missing");
  const cells = (el: HTMLElement) => within(el.closest("tr")!).getAllByRole("cell").map(c => c.textContent);
  expect(cells(screen.getAllByText("容器")[0])).toEqual(["甲区", "demo", "web", "2.1", "容器", "2", "5"]);
  expect(cells(screen.getByText("主机")).slice(-2)).toEqual(["0", "—"]);
  expect(cells(screen.getByText("missing")).slice(-4)).toEqual(["—", "容器", "—", "—"]);
  expect(screen.queryByText("foreign")).toBeNull();
  expect(screen.queryByText(L.platform)).toBeNull();
  expect(link()?.getAttribute("href")).toBe("/console/env/a/monitor/metrics");
  expect(calls).toEqual([business("a")]);
});

it.each([false, true])("平台汇总按需一次，选目标后才单独查详情权限 %s", async allowed => {
  const { calls } = mount(call => call === global
    ? Response.json({ versionDistribution: [row("a"), row("b", "queue"), row("x", "outside")] })
    : Response.json(access("b", allowed ? [read] : [])), [system], [system]);
  expect(screen.queryByText(L.local)).toBeNull();
  expect(calls).toEqual([]);
  open(L.platform);
  await screen.findByText("queue");
  expect(screen.queryByText("outside")).toBeNull();
  expect(link()).toBeNull();
  expect(calls).toEqual([global]);
  fireEvent.mouseDown(screen.getByRole("combobox", { name: L.env }));
  const option = await waitFor(() => screen.getAllByText("乙区").find(e => e.closest(".ant-select-item-option")) ??
    expect.fail("no option"));
  fireEvent.click(option);
  if (allowed) {
    await screen.findByText(L.detail);
    expect(link()?.getAttribute("href")).toBe("/console/env/b/monitor/metrics");
  } else {
    await screen.findByText(L.noAccess);
    expect(link()).toBeNull();
  }
  expect(screen.queryByText("web")).toBeNull();
  expect(calls).toEqual([global, nav("b")]);
});

it("只有合并权限列表出现平台键，不开放跨环境读取", async () => {
  const { calls } = mount(() => reply("a"), [system]);
  expect(screen.getByText("dashboard")).toBeTruthy();
  expect(screen.queryByRole("tab")).toBeNull();
  expect(calls).toEqual([]);
});

it.each([
  [{ envId: "a", versionDistribution: [] }, L.empty],
  [{ envId: "a" }, L.unavailable],
  [{ envId: "b", versionDistribution: [row("b", "other")] }, L.unavailable],
  [{ envId: "a", versionDistribution: null }, L.unavailable],
] as const)("空列表、空字段和错误环境分开显示 %#", async (data, expected) => {
  mount(() => Response.json(data));
  open(L.local);
  await screen.findByText(expected);
  expect(screen.queryByText("other")).toBeNull();
});

it("平台 403 不泄露原结果也不回退到逐环境请求", async () => {
  const { calls } = mount(() => Response.json({ error: { message: "private" } }, { status: 403 }), [system], [system]);
  open(L.platform);
  await screen.findByText(msg.shell.states.forbiddenBlockTitle);
  expect(screen.queryByText("private")).toBeNull();
  expect(calls).toEqual([global]);
});

it.each(["切换环境", "同号切换主体类型", "撤权后恢复"])("%s 后迟回不串数据", async kind => {
  let release!: (value: Response) => void;
  const pending = new Promise<Response>(resolve => { release = resolve; });
  const next = kind === "切换环境" ? "b" : "a";
  const { client, calls, router } = mount(vi.fn().mockReturnValueOnce(pending).mockReturnValueOnce(reply(next, row(next, "current"))));
  open(L.local);
  await waitFor(() => expect(calls).toEqual([business("a")]));
  if (kind === "切换环境") await act(() => router.navigate(home(next)));
  else if (kind === "同号切换主体类型") await act(async () => { client.setQueryData(authKeys.me, user("service_account")); });
  else {
    await act(async () => { client.setQueryData(authKeys.navigation("a"), access("a", [])); });
    await waitFor(() => expect(screen.queryByText(L.local)).toBeNull());
    await act(async () => { client.setQueryData(authKeys.navigation("a"), access("a", [read])); });
  }
  await screen.findByText("dashboard");
  open(L.local);
  await screen.findByText("current");
  await act(async () => release(reply("a", row("a", "stale"))));
  expect(screen.getByText("current")).toBeTruthy();
  expect(screen.queryByText("stale")).toBeNull();
  expect(calls).toEqual([business("a"), business(next)]);
});

it("同号切换主体类型时丢掉已读到的旧数据，只重读一次", async () => {
  const { client, calls } = mount(vi.fn()
    .mockReturnValueOnce(reply("a", row("a", "old")))
    .mockReturnValueOnce(reply("a", row("a", "current"))));
  open(L.local);
  await screen.findByText("old");
  await act(async () => { client.setQueryData(authKeys.me, user("service_account")); });
  await screen.findByText("dashboard");
  open(L.local);
  await screen.findByText("current");
  expect(screen.queryByText("old")).toBeNull();
  expect(calls).toEqual([business("a"), business("a")]);
});
