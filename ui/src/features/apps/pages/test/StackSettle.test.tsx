import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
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
