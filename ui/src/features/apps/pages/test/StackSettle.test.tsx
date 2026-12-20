import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { GroupDiagram } from "../../sections/GroupDiagram";
import { StackDetailPage } from "../StackDetailPage";

const S = msg.apps.stacks;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function mount(status: string, targetStatus: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true } });
  client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging" }]);
  client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: ["deploy.stack:read", "deploy.stack:execute"] });
  const posts: { path: string; body: unknown }[] = [];
  const stack = {
    id: "stk-1", name: "redis-deploy", templateId: "tpl-1", templateVersion: "1.0.0", serviceName: "redis", status,
    executionRunId: "run-1", createdBy: "u1", createdAt: "2026-12-20T08:00:00Z", parameters: {},
    run: { id: "run-1", status, steps: [{ id: "st-1", stepKey: "s1", name: "安装", executorType: "script", status: targetStatus,
      targets: [{ id: "t-1", targetKey: "10.0.0.1", targetKind: "host", status: targetStatus, attemptCount: 1, maxAttempts: 1 }] }] },
  };
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const path = new URL(url, "http://local").pathname;
    if (init?.method === "POST") {
      posts.push({ path, body: init.body ? JSON.parse(String(init.body)) : undefined });
      return Response.json(stack);
    }
    if (path.endsWith("/deploy/stacks/stk-1")) return Response.json(stack);
    return Response.json({ stackId: "stk-1", executionRunId: "run-1", events: [] });
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/apps/stacks/:id", element: <StackDetailPage /> }], {
    initialEntries: ["/console/env/lab/apps/stacks/stk-1"],
  });
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App><QueryClientProvider client={client}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider></App>
    </ConfigProvider>,
  );
  return posts;
}

it("待核对的堆栈直接给出核对、确认成功、确认失败，确认理由选填（P-08）", async () => {
  const posts = mount("unconfirmed", "unconfirmed");
  fireEvent.click(await screen.findByRole("button", { name: S.reconcile }));
  await waitFor(() => expect(posts.map(p => p.path)).toEqual(["/api/v1/environments/lab/deploy/stacks/stk-1/actions/reconcile"]));
  fireEvent.click(screen.getByRole("button", { name: S.confirmFailed }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: S.confirmFailed }));
  await waitFor(() => expect(posts.at(-1)?.path).toBe("/api/v1/environments/lab/deploy/stacks/stk-1/actions/abandon"));
  expect(posts.at(-1)?.body).toEqual({});
});

it("带警告完成的堆栈可以重新执行带警告的步骤（P-07）", async () => {
  mount("succeeded_with_warnings", "succeeded_with_warnings");
  expect(await screen.findByRole("button", { name: S.retryWarned })).toBeTruthy();
  expect(screen.queryByRole("button", { name: S.confirmSucceeded })).toBeNull();
});

it("堆栈详情将步骤执行类型与目标类型映射为中文，且编排图列表覆盖内置主机步骤（P6-08）", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true } });
  client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging" }]);
  client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: ["deploy.stack:read"] });
  const stack = {
    id: "stk-dual", name: "p608-primary-stack", templateId: "tpl-dual", templateName: "p608-dual-node-svc",
    templateVersion: "1.0.0", templateRevision: "r".repeat(64), serviceName: "p608-demo-svc", status: "failed",
    executionRunId: "run-dual", createdBy: "initial-admin", createdAt: "2026-12-20T13:16:29Z", parameters: {},
    run: {
      id: "run-dual", envId: "lab", kind: "template", name: "p608-primary-stack", status: "failed",
      steps: [
        {
          id: "st-file", stepKey: "distribute-cfg", name: "分发配置文件", executorType: "sendFile", position: 1, status: "succeeded",
          targets: [
            { id: "t-1", targetKey: "p608-agent-1", targetKind: "host", status: "succeeded", attemptCount: 1, maxAttempts: 1 },
            { id: "t-2", targetKey: "p608-agent-2", targetKind: "host", status: "succeeded", attemptCount: 1, maxAttempts: 1 },
          ],
        },
        {
          id: "st-api", stepKey: "notify-upstream", name: "受控HTTPS回调通知", executorType: "sendAPI", position: 2, status: "failed",
          targets: [
            { id: "t-3", targetKey: "platform", targetKind: "external", status: "failed", attemptCount: 1, maxAttempts: 1, errorMessage: "接口响应与预期不符，请先核对上游结果" },
          ],
        },
      ],
    },
  };
  vi.stubGlobal("fetch", async (url: string) => {
    const path = new URL(url, "http://local").pathname;
    if (path.endsWith("/deploy/stacks/stk-dual")) return Response.json(stack);
    return Response.json({ stackId: "stk-dual", executionRunId: "run-dual", events: [] });
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/apps/stacks/:id", element: <StackDetailPage /> }], {
    initialEntries: ["/console/env/lab/apps/stacks/stk-dual"],
  });
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App><QueryClientProvider client={client}><ConfirmProvider><RouterProvider router={router} /></ConfirmProvider></QueryClientProvider></App>
    </ConfigProvider>,
  );

  expect(await screen.findByText("文件分发")).toBeTruthy();
  expect(screen.getAllByText("主机")).toHaveLength(2);
  expect(screen.queryByText("sendFile")).toBeNull();
  expect(screen.queryByText("host")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: /受控HTTPS回调通知/ }));
  expect(await screen.findByText("调用接口")).toBeTruthy();
  expect(screen.getByText("外部")).toBeTruthy();
  expect(screen.getByText("接口响应与预期不符，请先核对上游结果")).toBeTruthy();
  expect(screen.queryByText("sendAPI")).toBeNull();
  expect(screen.queryByText("external")).toBeNull();

  cleanup();
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <GroupDiagram columns={[{
        key: "m1", label: "m1", source: "配置模板 · 1.0.0",
        steps: [{ id: "m1:sed", key: "m1:sed", label: "替换应用配置", type: "sedProfile", status: "", deps: [] }],
      }]} />
    </ConfigProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "列表视图" }));
  expect(await screen.findByText("文本替换")).toBeTruthy();
  expect(screen.queryByText("sedProfile")).toBeNull();
});
