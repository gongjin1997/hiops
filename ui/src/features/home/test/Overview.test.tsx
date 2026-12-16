import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { evidence, summarize, type HomeHost, type HomeIncident } from "@/lib/overview/health";
import { inProgress, readProjects } from "@/lib/overview/projects";
import { HomePage } from "../pages/HomePage";

const host = (id: string, online: boolean): HomeHost => ({
  id, hostName: id, address: "192.0.2.1", lifecycleStatus: "active", channelType: "agent", goNodeId: id, goNodeOnline: online,
});
const incident = (sourceId: string, state: string, sourceResolvedAt?: string): HomeIncident =>
  ({ id: 1, kind: "node", sourceId, state, sourceResolvedAt, name: sourceId, lastSeen: "" });
const project = (id: string, envId = "a") => ({ id, envId, name: id, status: "running", scenario: "deploy", updatedAt: "" });

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("进行中与停止、待验收及验证失败分开", () => {
  expect(["running", "stopped", "failed", "verifying", "verify_failed", "planned", "draft",
    "pending_acceptance", "accepted", "approved", "abandoned"].filter(inProgress)).toEqual(["running", "verifying"]);
});

it("同名按编号和完整游标逐页读回", async () => {
  const nextCursor = "+a/b?c=1";
  const fetcher = vi.fn(async (url: string) => {
    const cursor = new URL(url, "https://fixture.invalid").searchParams.get("cursor");
    if (cursor) expect(cursor).toBe(nextCursor);
    return Response.json({ items: [{ ...project(cursor ? "2" : "1"), name: "same" }], nextCursor: cursor ? undefined : nextCursor });
  });
  vi.stubGlobal("fetch", fetcher);
  const rows = await readProjects("a", new AbortController().signal, () => true);
  expect(rows.map(x => x.id)).toEqual(["1", "2"]);
  expect(fetcher).toHaveBeenCalledTimes(2);
});
it.each([
  { items: [project("1")] },
  { items: [project("2", "b")] },
  { items: [project("2")], nextCursor: "a" },
  { items: [], nextCursor: "b" },
  { items: null },
  { items: [project("")] },
])("错误续页不发布部分统计 %#", async page => {
  const fn = vi.fn().mockResolvedValueOnce(Response.json({ items: [project("1")], nextCursor: "a" }))
    .mockResolvedValueOnce(Response.json(page));
  vi.stubGlobal("fetch", fn);
  await expect(readProjects("a", new AbortController().signal, () => true)).rejects.toThrow();
  expect(fn).toHaveBeenCalledTimes(2);
});

it("双通道未恢复与已恢复、单通道失联、主控曾应答和未接入分别判定", () => {
  const dual = { ...host("dual", false), saltMasterId: 1, saltMinionId: "s" };
  const salt = { ...dual, id: "salt", goNodeId: undefined, channelType: "salt" };
  const plain = { ...salt, id: "plain", channelType: "none", saltMasterId: undefined, saltMinionId: undefined };
  const classify = evidence([incident("dual", "acknowledged"), incident("online", "closed"),
    incident("resolved", "closed", "2026-12-12T00:00:00Z")], new Set([1]));
  const data = summarize([host("lost", false), host("online", true), host("resolved", true), dual, salt, plain], classify);
  expect(data.counts).toEqual({ ok: 1, warn: 2, err: 1, idle: 1, unknown: 1 });
  expect(data.abnormal).toBe(3);
  expect(classify(salt).why).toContain("曾应答");
  expect(evidence([], new Set([1]))(dual).state).toBe("unknown");
  expect(evidence([])({ ...dual, goNodeOnline: true }).state).toBe("ok");
});
it("无权、告警上限与明确未恢复分开", () => {
  const row = host("online", true);
  const capped = Array.from({ length: 300 }, (_, i) => incident(String(i), "resolved"));
  expect(evidence()(row).state).toBe("unknown");
  expect(evidence(capped)(row).state).toBe("unknown");
  capped[0] = incident("online", "closed");
  expect(evidence(capped)(row).state).toBe("warn");
});

it.each(["权限", "环境", "身份", "错属"])("切换%s中断请求，迟回和旧游标不能进入新范围", async kind => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const nav = (environmentId: string, permissions = ["cmdb.asset:read", "delivery.project:read"]) => ({ environmentId, permissions });
  client.setQueryData(authKeys.me, { user: { id: "u" } });
  client.setQueryData(authKeys.bootstrap, { site: { timezone: "Asia/Shanghai" } });
  client.setQueryData(envKeys.list, [{ id: "a" }, { id: "b" }]);
  for (const id of ["a", "b"]) client.setQueryData(authKeys.navigation(id), nav(id));
  let changed = false;
  const held: Array<() => void> = [];
  const signals: AbortSignal[] = [];
  const requests: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit) => {
    requests.push(url);
    const env = url.includes("/b/") ? "b" : "a";
    expect(init.method).toBe("GET");
    const data = (key: string) => Response.json(url.endsWith("/hosts") ?
      { items: [host(key, false)], total: 1 } : { items: [project(key, env)], nextCursor: key === "late" ? "old" : undefined });
    if (changed) return data("fresh");
    signals.push(init.signal!);
    return new Promise<Response>(resolve => held.push(() => resolve(data("late"))));
  }));
  const router = createMemoryRouter([{ path: "/console/env/:env/home", element: <HomePage /> }], { initialEntries: ["/console/env/a/home"] });
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
  render(<ConfigProvider theme={{ token: { motion: false } }}><App><QueryClientProvider client={client}>
    <RouterProvider router={router} />
  </QueryClientProvider></App></ConfigProvider>);
  await waitFor(() => expect(held).toHaveLength(2));
  changed = true;
  await act(async () => {
    if (kind === "环境") await router.navigate("/console/env/b/home");
    else if (kind === "身份") client.setQueryData(authKeys.me, { user: { id: "u2" } });
    else client.setQueryData(authKeys.navigation("a"), kind === "权限" ? nav("a", []) : nav("b"));
  });
  await waitFor(() => expect(signals.every(s => s.aborted)).toBe(true));
  await act(async () => held.forEach(release => release()));
  if (kind === "身份" || kind === "环境") {
    expect(await screen.findByText("fresh")).toBeTruthy();
    expect(await screen.findByRole("gridcell", { name: /fresh/ })).toBeTruthy();
  } else expect(requests).toHaveLength(2);
  expect(screen.queryByText("late")).toBeNull();
  expect(screen.queryByRole("gridcell", { name: /late/ })).toBeNull();
  expect(requests.some(url => url.includes("cursor="))).toBe(false);
});
