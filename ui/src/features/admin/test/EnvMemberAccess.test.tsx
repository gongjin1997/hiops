import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { setUnauthenticatedHandler } from "@/lib/request/client";
import { msg } from "@/i18n";
import { adminKeys } from "../api";
import { Component } from "../routes";

const A = "/api/v1/system/environments/a/members";
const B = "/api/v1/system/environments/b/members";
const me = { user: { id: "me", subjectType: "user", isAdmin: false } };
const member = { id: "other", username: "other", name: "甲成员", role: "viewer", level: "read", status: "active" };
const peer = { ...member, id: "next", username: "next", name: "乙成员" };
const grant = (id: string, write = true) => {
  const permissions = write ? ["env.member:read", "env.member:write"] : ["env.member:read"];
  return { environmentId: id, permissions, envPermissions: permissions, platformPermissions: [], items: [] };
};
const click = async (name: string) => fireEvent.click(await screen.findByRole("button", { name }));
const M = msg.admin.env.members;
const C = msg.admin.common;
const fail = (status: number) => Response.json({ error: { message: "private-error" } }, { status });
type Read = { path: string; method: string; signal?: AbortSignal | null };
const calls: Read[] = [];

function mount(reply?: (call: Read) => Response | Promise<Response> | undefined, nav = grant("a"), section = "members") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, me);
  client.setQueryData(envKeys.list, [{ id: "a", name: "甲区" }, { id: "b", name: "乙区" }]);
  client.setQueryData(authKeys.navigation("a"), nav);
  client.setQueryData(authKeys.navigation("b"), grant("b"));
  vi.stubGlobal("fetch", async (input: string, init: RequestInit) => {
    const path = new URL(input, "http://localhost").pathname;
    const call = { path, method: init.method!, signal: init.signal };
    calls.push(call);
    const custom = reply?.(call);
    if (custom) return custom;
    if (call.method === "GET" && path === A) return Response.json([member]);
    if (call.method === "GET" && path === B) return Response.json([peer]);
    return fail(404);
  });
  const router = createMemoryRouter([{ path: "/console/admin/*", element: <Component /> }],
    { initialEntries: ["/console/admin/environments/a/" + section] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}><App>
    <QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>
  </App></ConfigProvider>);
  return { client, router };
}

beforeEach(() => {
  calls.length = 0;
  const get = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => get(el));
});
afterEach(() => {
  cleanup();
  setUnauthenticatedHandler(null);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(calls.some(c => c.path === "/api/v1/accounts" || c.path === A.slice(0, -8))).toBe(false);
});

it.each([grant("b"), grant("a", false), { ...grant("a"), envPermissions: [] }])(
  "错环境、降级或缺少目标授权，成员不挂载 %#", async nav => {
    mount(undefined, nav);
    await screen.findByText(msg.shell.states.forbiddenBlockTitle);
    expect(calls).toHaveLength(0);
    expect(screen.queryByText(M.add)).toBeNull();
  });

it("成员权限不能打开同级平台设置", async () => {
  mount(undefined, grant("a"), "basic");
  await screen.findByText(msg.shell.states.forbiddenPageTitle);
  expect(calls).toHaveLength(0);
});

it("环境管理只按登录名查找，三级说明可见，变更输入不得沿用旧选择", async () => {
  mount(call => call.path.endsWith("/lookup") ? Response.json(peer) : undefined);
  await click(M.add);
  for (const text of Object.values(C.levelHints)) expect(screen.getByText(text)).toBeTruthy();
  const input = screen.getByPlaceholderText(M.lookupPlaceholder);
  fireEvent.change(input, { target: { value: peer.username } });
  await click(M.lookupBtn);
  await screen.findByText(M.lookupFound(peer.name, peer.username));
  fireEvent.change(input, { target: { value: "another" } });
  await click(C.save);
  expect(calls.map(c => c.method)).toEqual(["GET", "GET"]);
});

it.each(["list", "lookup", "PUT", "DELETE"])("%s 期间撤权，取消请求，迟到的 401 不得触发重定向", async stage => {
  let finish!: (v: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const match = (c: Read) => stage === "list" ? c.path === A : stage === "lookup" ? c.path.endsWith("/lookup") : c.method === stage;
  const { client } = mount(c => match(c) ? pending : undefined);
  const redirect = vi.fn();
  setUnauthenticatedHandler(redirect);
  if (stage === "lookup") {
    await click(M.add);
    fireEvent.change(screen.getByPlaceholderText(M.lookupPlaceholder), { target: { value: peer.username } });
    await click(M.lookupBtn);
  }
  if (stage === "PUT") {
    await click(M.adjustLevel);
    await click(C.save);
  }
  if (stage === "DELETE") {
    await click(C.remove);
    fireEvent.click(within(await screen.findByRole("tooltip")).getByRole("button", { name: C.remove }));
  }
  await waitFor(() => expect(calls.some(match)).toBe(true));
  const count = calls.length;
  act(() => { client.setQueryData(authKeys.navigation("a"), grant("a", false)); });
  await screen.findByText(msg.shell.states.forbiddenBlockTitle);
  expect(calls.find(match)?.signal?.aborted).toBe(true);
  await act(async () => { finish(fail(401)); await pending; });
  expect(redirect).not.toHaveBeenCalled();
  expect(screen.queryByText(member.name)).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(calls).toHaveLength(count);
  await waitFor(() => expect(client.getQueriesData({ queryKey: adminKeys.envMembers("a") })).toEqual([]));
});

it.each(["换环境", "换用户"])("%s 期间中断调整，丢弃迟回，恢复后重读且不重发", async change => {
  let finish!: (v: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const { client, router } = mount(c => c.method === "PUT" ? pending : undefined);
  await click(M.adjustLevel);
  await click(C.save);
  await waitFor(() => expect(calls.some(c => c.method === "PUT")).toBe(true));
  if (change === "换环境") {
    await act(() => router.navigate("/console/admin/environments/b/members"));
    await screen.findByText(peer.name);
  } else {
    act(() => {
      client.setQueryData(authKeys.navigation("a"), grant("a", false));
      client.setQueryData(authKeys.me, { user: { ...me.user, id: "next" } });
    });
    await screen.findByText(msg.shell.states.forbiddenBlockTitle);
  }
  expect(screen.queryByText(member.name)).toBeNull();
  expect(calls.find(c => c.method === "PUT")?.signal?.aborted).toBe(true);
  await act(async () => { finish(Response.json(member)); await pending; });
  expect(screen.queryByText(M.levelUpdated)).toBeNull();
  expect(calls.filter(c => c.path === A)).toHaveLength(1);
  if (change === "换环境") await act(() => router.navigate("/console/admin/environments/a/members"));
  else act(() => { client.setQueryData(authKeys.me, me); client.setQueryData(authKeys.navigation("a"), grant("a")); });
  await screen.findByText(member.name);
  expect(calls.filter(c => c.path === A)).toHaveLength(2);
  expect(calls.filter(c => c.method !== "GET")).toHaveLength(1);
});

it("错属的查找结果不能转为可保存账号", async () => {
  mount(c => c.path.endsWith("/lookup") ? Response.json(peer) : undefined);
  await click(M.add);
  fireEvent.change(screen.getByPlaceholderText(M.lookupPlaceholder), { target: { value: "different" } });
  await click(M.lookupBtn);
  await screen.findByText(msg.common.errors.internal);
  await click(C.save);
  expect(calls.every(c => c.method === "GET")).toBe(true);
});
