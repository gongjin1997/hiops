import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { ConfigCenterPage } from "../ConfigCenterPage";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("ConfigCenterPage 分栏列宽精简与次要列恢复（DEF-FE-B2-08）", () => {
  it("默认仅展示键、值与操作列避免双视口横溢，分组/说明/修改人/更新时间可恢复", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true } });
    client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging" }]);
    client.setQueryData(authKeys.navigation("lab"), {
      environmentId: "lab",
      permissions: ["config.item:read", "config.item:write"],
    });
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "http://local").pathname;
      if (path.endsWith("/config-center/items")) {
        return Response.json({
          items: [{
            id: "c1",
            key: "db.pool.max",
            value: "32",
            labelId: "default",
            description: "连接池上限",
            sensitive: false,
            hasValue: true,
            updatedBy: "initial-admin",
            updatedAt: "2026-12-17T08:00:00Z",
          }],
        });
      }
      return Response.json({ items: [] });
    });
    const router = createMemoryRouter([{ path: "/console/env/:env/config/items", element: <ConfigCenterPage /> }], {
      initialEntries: ["/console/env/lab/config/items"],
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

    expect(await screen.findByRole("link", { name: "db.pool.max" })).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: msg.config.items.cols.value })).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: msg.config.items.cols.updatedBy })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.config.items.cols.updatedAt })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: msg.common.columnSettings }));
    const colList = await screen.findByRole("list", { name: msg.common.columnSettings });
    fireEvent.click(within(colList).getByRole("checkbox", { name: msg.config.items.cols.updatedBy }));
    expect(await screen.findByRole("columnheader", { name: msg.config.items.cols.updatedBy })).toBeTruthy();
    expect(screen.getByText(msg.audit.initialAdmin)).toBeTruthy();
  });
});
