import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { formatAuditAction } from "@/lib/audit/format";
import { AuditPage } from "../pages/AuditPage";

const row = {
  id: 708, projectId: "lab", occurredAt: "2026-12-17T12:00:00Z",
  actorId: "u1", actorName: "验收管理", actorType: "user",
  action: "cmdb.host.create", resourceType: "cmdb", resourceId: "audit-host",
  outcome: "success", sourceIp: "127.0.0.1", requestId: "req-host",
  verificationStatus: "verified",
};
const head = { items: [row], first: "start", total: 2, hasMore: true, next: "next" };
const tail = { items: [{ ...row, id: 700, actorName: "实施人员" }], first: "start", total: 0, hasMore: false };

function mount(first: typeof head | typeof tail = head) {
  const calls: URLSearchParams[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(authKeys.bootstrap, { site: { timezone: "Asia/Shanghai" } });
  client.setQueryData(authKeys.me, { user: { id: "u1", subjectType: "user" } });
  client.setQueryData(envKeys.list, [{ id: "lab", name: "验收" }]);
  client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: ["audit.log:read"] });
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    const params = new URL(url, "https://fixture.invalid").searchParams;
    calls.push(params);
    return Response.json(params.get("before") === "next" ? tail : first);
  }));
  const router = createMemoryRouter([{ path: "/console/env/:env/audit", element: <AuditPage /> }], {
    initialEntries: ["/console/env/lab/audit?range=all&resourceType=cmdb"],
  });
  render(<ConfigProvider theme={{ token: { motion: false } }}>
    <QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>
  </ConfigProvider>);
  return calls;
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("详情分别展示源记录编号和请求编号", async () => {
  mount();
  fireEvent.click(await screen.findByRole("button", { name: formatAuditAction(row.action) }));
  expect(await screen.findByText("请求编号")).toBeTruthy();
  expect(screen.getByText("req-host")).toBeTruthy();
  expect(screen.getByText("记录编号")).toBeTruthy();
  expect(screen.getByText("708")).toBeTruthy();
});

it("全部时间翻回首屏沿用原记录范围，手动刷新才读取新范围", async () => {
  const calls = mount();
  await screen.findByText("验收管理");
  fireEvent.click(screen.getByText("下一页"));
  await screen.findByText("实施人员");
  fireEvent.click(screen.getByText("上一页"));
  await screen.findByText("验收管理");
  expect(calls.map(q => q.get("before"))).toEqual([null, "next", "start"]);
  fireEvent.click(screen.getByRole("button", { name: /刷新/ }));
  await waitFor(() => expect(calls).toHaveLength(4));
  expect(calls[3].has("before")).toBe(false);
  expect(calls.every(q => q.get("resourceType") === "cmdb")).toBe(true);
});

it("服务端缺少首屏范围时可以看详情，不能从新范围导出", async () => {
  mount({ ...head, first: "" });
  await screen.findByText("验收管理");
  expect(screen.getByRole("button", { name: "导出全部" })).toHaveProperty("disabled", true);
});

it("同一个筛选面板可以同时提交主体、对象、动作和结果", async () => {
  const calls = mount();
  await screen.findByText("验收管理");
  fireEvent.click(screen.getByRole("button", { name: "更多筛选" }));
  const apply = await screen.findByRole("button", { name: "应用筛选" });
  const form = apply.closest("form")!;
  const filters = { actor: "验收管理", object: "audit-host", action: "cmdb.host.create" };
  for (const [id, value] of Object.entries(filters)) {
    fireEvent.change(form.querySelector(`#${id}`)!, { target: { value } });
  }
  const outcome = form.querySelector("#outcome");
  expect(outcome).toBeTruthy();
  fireEvent.mouseDown(outcome!);
  fireEvent.click(await screen.findByText("失败"));
  fireEvent.click(apply);
  await waitFor(() => expect(calls).toHaveLength(2));
  expect(Object.fromEntries(calls[1])).toMatchObject({ ...filters, resourceType: "cmdb", outcome: "failure" });
});

it("在续页刷新只读新的首页，不用旧游标发起中间请求", async () => {
  const calls = mount();
  await screen.findByText("验收管理");
  fireEvent.click(screen.getByText("下一页"));
  await screen.findByText("实施人员");
  fireEvent.click(screen.getByRole("button", { name: "刷新" }));
  await screen.findByText("验收管理");
  expect(calls.map(q => q.get("before"))).toEqual([null, "next", null]);
});
