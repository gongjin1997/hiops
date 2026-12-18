import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { TokensPage } from "../TokensPage";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("管理列表页默认列精简与统一状态字典（DEF-FE-B2-08 / W08）", () => {
  it("访问令牌页默认隐藏创建与到期时间避免 1280 横溢，支持按列设置恢复", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true } });
    client.setQueryData(authKeys.navigation(""), {
      permissions: ["system.user:read", "system.user:write"],
      platformPermissions: ["system.user:read", "system.user:write"],
    });
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "http://local").pathname;
      if (path.endsWith("/system/tokens")) {
        return Response.json({
          items: [{
            id: "tk-1",
            name: "平台只读令牌",
            ownerId: "u1",
            tokenPrefix: "hiops_9999",
            createdAt: "2026-12-01T00:00:00Z",
            expiresAt: "2099-01-01T00:00:00Z",
            lastUsedAt: "2026-12-17T08:00:00Z",
            lastUsedIp: "127.0.0.1",
          }],
        });
      }
      if (path.endsWith("/system/accounts")) {
        return Response.json([{ id: "u1", name: "平台管理员", username: "admin" }]);
      }
      return Response.json([]);
    });
    const router = createMemoryRouter([{ path: "/console/admin/tokens", element: <TokensPage /> }], {
      initialEntries: ["/console/admin/tokens"],
    });
    render(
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

    expect(await screen.findByText("平台只读令牌")).toBeTruthy();
    expect(screen.getByText(msg.status.tokenHealth.active)).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: msg.admin.tokens.cols.createdAt })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.admin.tokens.cols.expiresAt })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: msg.common.columnSettings }));
    const colList = await screen.findByRole("list", { name: msg.common.columnSettings });
    fireEvent.click(within(colList).getByRole("checkbox", { name: msg.admin.tokens.cols.expiresAt }));
    expect(await screen.findByRole("columnheader", { name: msg.admin.tokens.cols.expiresAt })).toBeTruthy();
  });
});
