import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component as AppsRoutes } from "../../routes";
import { ConfirmProvider } from "@/foundation";

const PERMS = ["deploy.template:read", "deploy.template:write"];

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("P5-24 G05 应用部署 TemplateEditorPage 基础字段 422 回跳聚焦与保稿", () => {
  it("从步骤页保存收到基础字段 name 422 时切回基础页、标红、聚焦并保留草稿", async () => {
    const writes: unknown[] = [];
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: PERMS, envPermissions: PERMS });
    client.setQueryData(authKeys.me, { user: { id: "operator", username: "operator", name: "测试员" } });
    client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "隔离环境", role: "operator" }]);

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string | URL, init?: RequestInit) => {
        const url = new URL(String(input), "http://localhost");
        const method = (init?.method ?? "GET").toUpperCase();
        if (method === "POST") {
          const body = init?.body && typeof init.body === "string" ? JSON.parse(init.body) : undefined;
          writes.push({ pathname: url.pathname, body });
          return Response.json(
            {
              error: {
                code: "VALIDATION_FAILED",
                message: "请求参数校验失败",
                details: {
                  fields: [{ field: "name", message: "模板名称包含非法字符" }],
                },
              },
            },
            { status: 422 },
          );
        }
        if (url.pathname.endsWith("/deploy/step-types")) {
          return Response.json({
            items: [{ type: "sleepStep", label: "等待", category: "basic", available: true, deprecated: false, requires: [] }],
          });
        }
        if (url.pathname.endsWith("/deploy/templates")) return Response.json({ items: [] });
        throw new Error(`unexpected fetch: ${method} ${url.pathname}`);
      }),
    );

    const router = createMemoryRouter(
      [{ path: "/console/env/:env/apps/*", element: <AppsRoutes /> }],
      { initialEntries: ["/console/env/lab/apps/templates/new"] },
    );
    render(
      <ConfigProvider locale={zhCN} theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <App>
          <QueryClientProvider client={client}>
            <ConfirmProvider>
              <RouterProvider router={router} />
            </ConfirmProvider>
          </QueryClientProvider>
        </App>
      </ConfigProvider>,
    );

    const nameInput = await screen.findByLabelText("模板名称") as HTMLInputElement;
    fireEvent.change(nameInput, { target: { value: "跨页签保留草稿" } });
    fireEvent.click(screen.getByRole("tab", { name: /步骤/ }));
    expect(screen.queryByLabelText("模板名称")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /保存/ }));

    expect(await screen.findByText("模板名称包含非法字符")).toBeTruthy();
    expect(writes).toHaveLength(1);
    const restoredName = await screen.findByLabelText("模板名称") as HTMLInputElement;
    expect(restoredName.value).toBe("跨页签保留草稿");
    await waitFor(() => {
      expect(restoredName.disabled).toBe(false);
      expect(document.activeElement).toBe(restoredName);
    });
  });
});
