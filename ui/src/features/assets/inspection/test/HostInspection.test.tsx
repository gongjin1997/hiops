import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { setUnauthenticatedHandler } from "@/lib/request/client";
import { NodesInspectionSection } from "../../sections/NodesSaltInspectSection";
import L from "../messages.json";

const grants = ["node.agent:read", "node.inspect:execute"];
const nav = (envPermissions = grants) => ({ environmentId: "a", permissions: grants, envPermissions });
const hosts = Array.from({ length: 33 }, (_, i) => ({ assetId: "host-" + i, hostName: "test-" + i,
  hostIp: "192.0.2." + (i + 1), channel: "agent", binding: "a".repeat(64) }));
const page = (items: object[]) => Response.json({ envId: "a", inspectedAt: "2026-12-16T07:00:00Z", items, total: items.length });
const response = (items = hosts) => page(items.map(h => ({ ...h, status: "timeout", fileStatus: "unchecked" })));
const rejected = (status: number) => Response.json({ error: { message: "private-diagnostic" } }, { status });

function mount(reply: (n: number) => Response | Promise<Response>) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "first", subjectType: "user" } });
  client.setQueryData(authKeys.navigation("a"), nav());
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", async (path: string, init: RequestInit) => {
    if (path !== "/api/v1/environments/a/salt/inspect" || init.method !== "POST") throw Error("unexpected route");
    calls.push(init);
    return reply(calls.length);
  });
  const router = createMemoryRouter([{ path: "/", element: <NodesInspectionSection env="a" /> },
    { path: "/leave", element: <div /> }]);
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}><App>
    <QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>
  </App></ConfigProvider>);
  return { client, router, calls };
}

const click = async (name: string) => fireEvent.click(await screen.findByText(name));
beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  setUnauthenticatedHandler(null);
});

it.each(["换人", "撤权", "离开", "停止"])("%s 时中断当前批次，不发第 33 台，迟回无跳转或覆盖", async change => {
  let finish!: (r: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const { calls, client, router } = mount(n => n === 1 ? page(hosts) : pending);
  const redirect = vi.fn();
  setUnauthenticatedHandler(redirect);
  await click(L.start);
  await click(L.submit);
  await waitFor(() => expect(calls.length).toBe(2));
  expect(JSON.parse(String(calls[1].body)).targets).toEqual(hosts.slice(0, 32).map(({ assetId, binding }) => ({ assetId, binding })));
  if (change === "换人") act(() => { client.setQueryData(authKeys.me, { user: { id: "second", subjectType: "user" } }); });
  if (change === "撤权") act(() => { client.setQueryData(authKeys.navigation("a"), nav([grants[0]])); });
  if (change === "离开") await act(() => router.navigate("/leave"));
  if (change === "停止") await click(L.stop);
  await waitFor(() => expect(calls[1].signal?.aborted).toBe(true));
  await act(async () => { finish(change === "换人" || change === "停止" ? response(hosts.slice(0, 32)) : rejected(401)); await pending; });
  expect(redirect).not.toHaveBeenCalled();
  expect(calls).toHaveLength(2);
  if (change === "停止") {
    expect(screen.getByText(L.stopped)).toBeTruthy();
    expect(screen.getByText("0 / 33 " + L.complete)).toBeTruthy();
  } else {
    expect(screen.queryByText(hosts[0].hostName)).toBeNull();
    expect(screen.queryByText(L.export)).toBeNull();
  }
});

it.each([403, 409])("单台复查拒绝 %i 同时清除已返回的其他主机和导出", async status => {
  const pair = hosts.slice(0, 2);
  const { calls } = mount(n => n === 1 ? page(pair) : n === 2 ? response(pair) : rejected(status));
  await click(L.start);
  await click(L.submit);
  await screen.findByText(L.export);
  fireEvent.click(screen.getAllByText(L.recheck)[1]);
  await screen.findByText(status === 403 ? L.lost : L.chooseAgain);
  expect(JSON.parse(String(calls[2].body))).toEqual({ mode: "check", targets: [{ assetId: pair[1].assetId, binding: pair[1].binding }] });
  expect(screen.queryByText(pair[0].hostName)).toBeNull();
  expect(screen.queryByText(L.export)).toBeNull();
  expect(document.body.innerHTML).not.toContain("private-diagnostic");
});

it("候选续页时撤权不沿用前一页，也不接受旧结果", async () => {
  let finish!: (r: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const { calls, client } = mount(n => n === 1 ? Response.json({ envId: "a", inspectedAt: "2026-12-16T07:00:00Z",
    items: hosts.slice(0, 1), total: hosts.length, nextCursor: "next" }) : pending);
  await click(L.start);
  await waitFor(() => expect(calls.length).toBe(2));
  expect(screen.queryByText(L.submit)).toBeNull();
  act(() => { client.setQueryData(authKeys.navigation("a"), nav([])); });
  await waitFor(() => expect(calls[1].signal?.aborted).toBe(true));
  await act(async () => { finish(page(hosts.slice(1))); await pending; });
  expect(screen.queryByText(L.start)).toBeNull();
  expect(screen.queryByText(L.submit)).toBeNull();
  expect(calls).toHaveLength(2);
});
