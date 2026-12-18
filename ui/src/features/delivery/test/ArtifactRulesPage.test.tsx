// 制品规则列表展示回归测试：内置规则优先展示已有中文名、消除重复英文副标题，同时保留自定义名称、合法路径模板与编辑表单值。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ArtifactRulesPage } from "../pages/ArtifactRulesPage";

const PERMS = ["delivery.rule:read", "delivery.rule:write"];

function mountRules() {
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith("/artifact-rulesets")) {
      return Response.json({
        items: [{ id: "rs-1", name: "默认交付规则集", description: "预置规则" }],
      });
    }
    if (url.pathname.endsWith("/artifact-rules")) {
      return Response.json({
        items: [
          {
            id: "r-builtin",
            rulesetId: "rs-1",
            name: "Base Image",
            nameCn: "基础镜像",
            storageRule: "{deploy_version}/backend/deployment/runtimes/",
            registryRule: "{repo}/{orga}/{image_name}:{image_version}",
            variables: ["deploy_version", "repo", "orga", "image_name", "image_version"],
          },
          {
            id: "r-custom",
            rulesetId: "rs-1",
            name: "custom-bundle",
            nameCn: "",
            storageRule: "{deploy_version}/custom/{service_name}/",
            registryRule: "",
            variables: ["deploy_version", "service_name"],
          },
        ],
      });
    }
    return Response.json({ items: [] });
  }));

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(envKeys.list, [{ id: "main", appId: "app-main", name: "默认环境", class: "development", role: "admin" }]);
  client.setQueryData(authKeys.navigation("main"), { environmentId: "main", items: [], permissions: PERMS });
  const router = createMemoryRouter([{ path: "/console/env/:env/delivery/artifact-rules", element: <ArtifactRulesPage /> }], {
    initialEntries: ["/console/env/main/delivery/artifact-rules"],
  });
  return render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ConfigProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("制品规则列表展示与编辑兼容", () => {
  it("内置规则仅展示中文名不附加英文副标题，保留自定义名称、路径模板及编辑原始值", async () => {
    const { container } = mountRules();

    expect(await screen.findByText("基础镜像")).toBeTruthy();
    // 内置规则有中文名时，单元格不重复展示英文副标题，悬停 title 保留完整对照
    const builtinCell = screen.getByText("基础镜像");
    expect(builtinCell.getAttribute("title")).toBe("基础镜像（Base Image）");
    expect(container.textContent).not.toContain("Base Image");

    // 缺少中文名的用户自定义规则回退展示原名称，路径模板原样保留
    expect(screen.getByText("custom-bundle")).toBeTruthy();
    expect(screen.getByText("{deploy_version}/backend/deployment/runtimes/")).toBeTruthy();
    expect(screen.getByText("{repo}/{orga}/{image_name}:{image_version}")).toBeTruthy();

    // 按原英文名搜索仍可命中
    const searchInput = screen.getByPlaceholderText(msg.delivery.rules.ruleSearch);
    fireEvent.change(searchInput, { target: { value: "Base Image" } });
    await waitFor(() => expect(screen.queryByText("custom-bundle")).toBeNull());
    expect(screen.getByText("基础镜像")).toBeTruthy();

    // 打开编辑抽屉：英文名与中文名原值均完整保留
    fireEvent.click(screen.getByRole("button", { name: msg.common.edit }));
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByDisplayValue("Base Image")).toBeTruthy();
    expect(dialog.getByDisplayValue("基础镜像")).toBeTruthy();
    expect(dialog.getByDisplayValue("{deploy_version}/backend/deployment/runtimes/")).toBeTruthy();
  });
});
