import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { formatActorName } from "@/lib/format";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { StacksPage } from "../StacksPage";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("StacksPage 单行紧凑绑定、默认隐藏次要列、W08 状态与内置账号展示（DEF-FE-B2-02）", () => {
  it("formatActorName 将 initial-admin 映射为中文“初始管理员”，保留普通用户姓名", () => {
    expect(formatActorName("initial-admin")).toBe(msg.audit.initialAdmin);
    expect(formatActorName("李工")).toBe("李工");
    expect(formatActorName("")).toBe("");
  });

  it("应用堆栈列表默认隐藏服务名/创建人、单行渲染模板绑定、使用统一状态字典且支持列设置恢复创建人显示初始管理员", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true } });
    client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging" }]);
    client.setQueryData(authKeys.navigation("lab"), {
      environmentId: "lab",
      permissions: ["deploy.stack:read", "deploy.stack:execute", "deploy.template:read"],
    });
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "http://local").pathname;
      if (path.endsWith("/deploy/stacks")) {
        return Response.json({
          items: [{
            id: "stk-1",
            name: "redis-cluster-deploy-01",
            templateId: "tpl-1",
            templateName: "redis-cluster-native",
            templateVersion: "1.0.0",
            templateRevision: "abcdef1234567890abcdef1234567890",
            serviceName: "redis-core",
            status: "succeeded",
            createdBy: "initial-admin",
            createdAt: "2026-12-17T08:00:00Z",
          }],
        });
      }
      return Response.json({ items: [] });
    });

    const router = createMemoryRouter([{ path: "/console/env/:env/apps/stacks", element: <StacksPage /> }], {
      initialEntries: ["/console/env/lab/apps/stacks"],
    });
    const { container } = render(
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <App>
          <QueryClientProvider client={client}>
            <ConfirmProvider>
              <RouterProvider router={router} />
            </ConfirmProvider>
          </QueryClientProvider>
        </App>
      </ConfigProvider>,
    );

    expect(await screen.findByRole("link", { name: "redis-cluster-deploy-01" })).toBeTruthy();
    // 模板绑定紧凑单行展示（无 CopyText 换行块）
    expect(screen.getByRole("link", { name: "redis-cluster-native · 1.0.0" })).toBeTruthy();
    expect(container.querySelector(".ant-typography-copy")).toBeNull();
    // 默认隐藏服务名和创建人列，控制 1280 表宽不溢出
    expect(screen.queryByRole("columnheader", { name: msg.apps.stacks.cols.service })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.apps.stacks.cols.creator })).toBeNull();
    // 打开列设置恢复创建人列后，initial-admin 映射为“初始管理员”而非原始英文
    fireEvent.click(screen.getByRole("button", { name: msg.common.columnSettings }));
    const colList = await screen.findByRole("list", { name: msg.common.columnSettings });
    fireEvent.click(within(colList).getByRole("checkbox", { name: msg.apps.stacks.cols.creator }));
    expect(await screen.findByText(msg.audit.initialAdmin)).toBeTruthy();
    expect(document.body.textContent).not.toContain("initial-admin");
  });
});
