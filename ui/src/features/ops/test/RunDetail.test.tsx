// 执行记录详情（页面设计 7.10）：类型显示中文名称；没有按钮时不留空的卡片头；
// 只有待核对的目标才有“操作”列，平时把宽度留给“说明”（DESIGN.md 10.2 第 3、6 条）。
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import type { KernelRun } from "../api";
import { Component } from "../routes";
import { ConfirmProvider } from "@/foundation";

const base = "/api/v1/environments/lab";

function run(status: string, targetStatus = status): KernelRun {
  return {
    id: "r", envId: "lab", name: "分发配置", createdAt: new Date().toISOString(), kind: "ops_job",
    actor: "owner", actorType: "user", status,
    steps: [{ id: "s", stepKey: "dispatch", executorType: "opsFileDispatch", runId: "r", status, name: "分发",
      input: { hosts: ["node-1"] }, targets: [{ id: "t", runId: "r", stepId: "s", status: targetStatus, targetKind: "host",
        targetKey: "node-1", attemptCount: 1, maxAttempts: 1, errorMessage: targetStatus === "failed" ? "目标路径里的链接指向不存在的位置" : undefined }] }],
  };
}

function mount(detail: KernelRun) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, [{ id: "lab", name: "甲区", class: "staging" }]);
  client.setQueryData(authKeys.me, { user: { id: "owner", subjectType: "user" } });
  client.setQueryData(authKeys.navigation("lab"), { permissions: ["ops.record:read", "ops.command:execute"] });
  vi.stubGlobal("fetch", async (input: string) => {
    if (input === base + "/executions/r") return Response.json(detail);
    throw new Error(input);
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/ops/*", element: <Component /> }],
    { initialEntries: ["/console/env/lab/ops/runs/r"] });
  return render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
    <App><QueryClientProvider client={client}><ConfirmProvider>
      <RouterProvider router={router} />
    </ConfirmProvider></QueryClientProvider></App>
  </ConfigProvider>);
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("成功的作业：类型写中文，没有空的卡片头，也没有操作列", async () => {
  const { container } = mount(run("succeeded"));
  expect(await screen.findByText("运维作业")).toBeTruthy();
  expect(screen.getByText("主机")).toBeTruthy();
  expect(screen.queryByText("ops_job")).toBeNull();
  expect(screen.queryByText("host")).toBeNull();
  expect(container.querySelector(".ant-card-head")).toBeNull();
  expect(screen.queryByRole("columnheader", { name: "操作" })).toBeNull();
  expect(screen.getByRole("columnheader", { name: "说明" })).toBeTruthy();
});

it("失败的作业：重试在卡片头，失败原因写在说明里，失败目标没有逐行操作", async () => {
  mount(run("failed"));
  expect(await screen.findByRole("button", { name: "重试失败项" })).toBeTruthy();
  expect(screen.getByText("目标路径里的链接指向不存在的位置")).toBeTruthy();
  expect(screen.queryByRole("columnheader", { name: "操作" })).toBeNull();
});

it("待核对的目标才有操作列", async () => {
  mount(run("unconfirmed"));
  expect(await screen.findByRole("columnheader", { name: "操作" })).toBeTruthy();
  expect(screen.getByText("重新核对结果")).toBeTruthy();
});
