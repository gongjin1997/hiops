// DEF-FE-06 回归测试：数据字典右侧表格默认隐藏次要列并接入列设置，避免 1280 横向溢出。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { DictionaryPage } from "../pages/DictionaryPage";

const PERMS = ["config.item:read", "config.dictionary:write"];

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("DEF-FE-06：数据字典右侧表格 1280 列宽收口", () => {
  it("默认只展示编码、内容、取值与操作列，次要列收进列设置", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({
      projectId: "lab",
      namespace: "platform",
      page: 1,
      total: 2,
      items: [
        { id: "cat-1", projectId: "lab", namespace: "platform", parentId: "0", parentCode: "0", code: "filePermission", name: "文件权限编码" },
        { id: "item-1", projectId: "lab", namespace: "platform", parentId: "0", parentCode: "filePermission", code: "0644", name: "-rw-r--r--", value: "0644", description: "默认文件权限", orderNum: 1 },
      ],
    })));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(authKeys.me, {
      user: { id: "u1", name: "管理员", username: "admin", isAdmin: true, subjectType: "user" },
      platformPermissions: PERMS,
      envPermissions: PERMS,
    });
    client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging", role: "admin", selected: true }]);
    client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", items: [], permissions: PERMS, envPermissions: PERMS, platformPermissions: PERMS });
    const router = createMemoryRouter([{ path: "/console/env/:env/config/dictionary", element: <DictionaryPage /> }], {
      initialEntries: ["/console/env/lab/config/dictionary"],
    });

    const { container } = render(
      <ConfigProvider theme={{ token: { motion: false } }}>
        <QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>
      </ConfigProvider>,
    );

    expect(await screen.findByText("-rw-r--r--")).toBeTruthy();
    const headers = Array.from(container.querySelectorAll("thead th")).map((th) => th.textContent?.trim());
    expect(headers).toEqual(["编码", "内容", "取值", "操作"]);
    expect(headers).not.toContain("说明");
    expect(headers).not.toContain("扩展字段");
    expect(headers).not.toContain("排序");
    expect(headers).not.toContain("是否加密");
  });
});
