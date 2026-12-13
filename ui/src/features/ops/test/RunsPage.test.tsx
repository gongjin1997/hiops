import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { MemoryRouter, Route, Routes } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../routes";

const base = "/api/v1/environments/lab";
const page = "/console/env/lab/ops/runs";
const date = "2024-02-29";
const read = "ops.record:read";
const observe = "observe.metric:read";
const check = { id: "r1", type: "ops_job", name: "探测一", typeLabel: "独立服务检查", detailPath: base + "/check-runs/r1" };
const flow = { id: "f1", type: "workflow_run", name: "编排一", detailPath: base + "/executions/workflow_run/f1" };
const calls: URL[] = [];
function mount(suffix = "", items: object[] = [check, flow], permissions = [read, observe, "ops.command:execute"]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.navigation("lab"), { permissions });
  client.setQueryData(envKeys.list, [{ id: "lab" }]);
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    const url = new URL(path, "http://localhost");
    calls.push(url);
    if (url.pathname === base + "/executions") {
      return Response.json({ items: items.map((r) => ({ status: "failed", object: "", actor: "", ...r })), total: 32 });
    }
    if (url.pathname === check.detailPath) {
      return Response.json({ id: "r1", status: "failed", summary: "探测未通过", results: [{ checkName: "检查一", verdict: "failed" }] });
    }
    if (url.pathname === flow.detailPath) {
      return Response.json({ type: flow.type, id: "f1", status: "failed", detail: { steps: [{ key: "wave", status: "failed", reason: "步骤失败" }] } });
    }
    return Response.json({ id: "k1", name: "原执行", status: "failed", steps: [] });
  }));
  render(
    <ConfigProvider locale={zhCN} theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App><QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[page + suffix]}>
          <Routes><Route path="/console/env/:env/ops/*" element={<Component />} /></Routes>
        </MemoryRouter>
      </QueryClientProvider></App>
    </ConfigProvider>,
  );
}
beforeEach(() => {
  calls.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("地址恢复日期、状态、类型、关键字与页码，重置回到首批", async () => {
  mount("?from=" + date + "&to=" + date + "&type=ops_job&status=failed&q=探测&pageSize=10&page=3");
  await screen.findByText(check.name);
  expect(Object.fromEntries(calls[0].searchParams)).toEqual({
    from: date, to: date, type: "ops_job", status: "failed", q: "探测", limit: "10", offset: "20",
  });
  await userEvent.click(screen.getByText("重置"));
  await waitFor(() => expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ limit: "10", offset: "0" }));
});

it("同为运维作业时采用中文来源，检查详情允许刷新且没有重试命令", async () => {
  mount();
  await screen.findByText("独立服务检查");
  const link = screen.getByRole("link", { name: check.name });
  const href = link.getAttribute("href")!;
  link.focus();
  await userEvent.keyboard("{Enter}");
  await screen.findByText("探测未通过");
  expect(calls.at(-1)?.pathname).toBe(check.detailPath);
  expect(screen.queryByText("重试失败项")).toBeNull();
  cleanup();
  mount(href.slice(page.length));
  await screen.findByText("检查一");
  expect(calls.at(-1)?.pathname).toBe(check.detailPath);
});

it.each([flow.detailPath, base + "/flows/runs/f1"])("原生编排跳入统一详情 %s", async (detailPath) => {
  mount("", [{ ...flow, detailPath }]);
  await userEvent.click(await screen.findByRole("link", { name: flow.name }));
  await screen.findByText("步骤失败");
  expect(calls.at(-1)?.pathname).toBe(flow.detailPath);
});

it("拒绝外部、跨环境、未知、错误编号和路径穿越来源", async () => {
  const paths = ["https://example.invalid" + check.detailPath, "/api/v1/environments/other/check-runs/r1",
    base + "/unknown/r1", base + "/check-runs/r2", base + "/check-runs/../r1", base + "/check-runs/%2e%2e", base + "/check-runs/r1?x=1"];
  mount("", paths.map((detailPath, i) => ({ ...check, id: i === 5 ? "%2e%2e" : "r1", name: "非法" + i, detailPath })));
  await screen.findByText("非法0");
  expect(screen.queryAllByRole("link", { name: /非法/ })).toHaveLength(0);
  expect(screen.queryByText("详情")).toBeNull();
});

it("无检查权限不显示入口，直达也不请求检查或内核", async () => {
  mount("", [check], [read]);
  await screen.findByText(check.name);
  expect(screen.queryByRole("link", { name: check.name })).toBeNull();
  cleanup();
  mount("/r1?source=check", [], [read]);
  await screen.findByText("没有权限访问此页面");
  expect(calls.map((url) => url.pathname)).toEqual([base + "/executions"]);
});

it("有效旧内核链接保留原详情和控制权限", async () => {
  mount("/k1");
  await screen.findByText("重试失败项");
  expect(calls[0].pathname).toBe(base + "/executions/k1");
  cleanup();
  mount("/k1", [], [read]);
  await screen.findAllByText("原执行");
  expect(screen.queryByText("重试失败项")).toBeNull();
});

it("未知详情来源不回退到内核", async () => {
  mount("/k1?source=unknown");
  await screen.findByText("页面不存在");
  expect(calls).toHaveLength(0);
});

it("相同标识的内核、检查和原生作业具有不同详情，发布原链接保留", async () => {
  mount("", [
    check,
    { ...check, name: "内核", detailPath: base + "/executions/r1" },
    { ...check, name: "历史", detailPath: base + "/executions/ops_job/r1" },
    { ...check, name: "发布", type: "release", detailPath: base + "/releases/r1" },
  ], [read, observe, "release.release:read"]);
  await screen.findByText(check.name);
  const href = (name: string) => screen.getByRole("link", { name }).getAttribute("href");
  expect(href("内核")).toBe(page + "/r1");
  expect(href("历史")).toBe(page + "/r1?source=ops_job");
  expect(href(check.name)).toBe(page + "/r1?source=check");
  expect(href("发布")).toBe("/console/env/lab/release/releases/r1");
});

it.each(["", "/r1?source=check", "/f1?source=workflow_run", "/k1"])("缺少执行读取权限不请求列表或详情 %s", async (path) => {
  mount(path, [], [observe]);
  await screen.findByText("没有权限访问此页面");
  expect(calls).toHaveLength(0);
});

it("日期框的清除按钮一次删除两个日期，保留状态与类型并回到第一页", async () => {
  mount("?from=" + date + "&to=" + date + "&type=ops_job&status=failed&page=2");
  await screen.findByText(check.name);
  const range = screen.getByPlaceholderText("结束日期").parentElement!.parentElement!;
  fireEvent.click(within(range).getByRole("button", { name: "清除" }));
  await waitFor(() => expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({
    type: "ops_job", status: "failed", limit: "20", offset: "0",
  }));
});
