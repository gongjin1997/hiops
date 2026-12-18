// 制品规则列表展示回归测试：内置规则优先展示已有中文名、消除重复英文副标题，同时保留自定义名称、合法路径模板与编辑表单值。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider, App } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ArtifactRulesPage } from "../pages/ArtifactRulesPage";

const PERMS = ["delivery.rule:read", "delivery.rule:write"];

function mountRules(
  onWrite?: (method: string, pathname: string, body: unknown) => Response | Promise<Response>,
) {
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, "http://localhost");
    const method = (init?.method ?? "GET").toUpperCase();
    if (method !== "GET" && onWrite) {
      const parsed = init?.body ? JSON.parse(String(init.body)) : undefined;
      return onWrite(method, url.pathname, parsed);
    }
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

  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  client.setQueryData(envKeys.list, [{ id: "main", appId: "app-main", name: "默认环境", class: "development", role: "admin" }]);
  client.setQueryData(authKeys.navigation("main"), { environmentId: "main", items: [], permissions: PERMS });
  const router = createMemoryRouter([{ path: "/console/env/:env/delivery/artifact-rules", element: <ArtifactRulesPage /> }], {
    initialEntries: ["/console/env/main/delivery/artifact-rules"],
  });
  return render(
    <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
      <App>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </App>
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

  it("保存规则收到后端 variables 422 时精确映射到 varsText、触发顶栏提示、保留草稿并聚焦 varsText（G05）", async () => {
    const writes: { method: string; path: string; body: unknown }[] = [];
    mountRules((method, pathname, body) => {
      writes.push({ method, path: pathname, body });
      return Response.json(
        {
          error: {
            code: "VALIDATION_FAILED",
            message: "请求参数校验失败",
            details: {
              fields: [{ field: "variables", message: "变量名、映射字段或取值规则无效" }],
            },
          },
        },
        { status: 422 },
      );
    });

    expect(await screen.findByText("基础镜像")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: msg.delivery.rules.newRule }));
    const dialog = within(await screen.findByRole("dialog"));

    const nameInput = dialog.getByLabelText(msg.delivery.rules.nameEn) as HTMLInputElement;
    const nameCnInput = dialog.getByLabelText(msg.delivery.rules.nameCn) as HTMLInputElement;
    const storageInput = dialog.getByLabelText(msg.delivery.rules.storePath) as HTMLInputElement;
    const varsInput = dialog.getByLabelText(msg.delivery.rules.vars) as HTMLTextAreaElement;

    fireEvent.change(nameInput, { target: { value: "bad-vars-rule" } });
    fireEvent.change(nameCnInput, { target: { value: "变量测试规则" } });
    fireEvent.change(storageInput, { target: { value: "{deploy_version}/pkg/" } });
    fireEvent.change(varsInput, { target: { value: "deploy_version\nbad-var" } });

    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0].method).toBe("POST");
    expect(writes[0].path).toContain("/artifact-rules");
    expect(writes[0].body).toMatchObject({
      rulesetId: "rs-1",
      name: "bad-vars-rule",
      nameCn: "变量测试规则",
      storageRule: "{deploy_version}/pkg/",
      variables: ["deploy_version", "bad-var"],
    });

    // variables 精确映射到 varsText 输入框下方、保留全部草稿且抽屉未关闭
    await waitFor(() => {
      const varsItem = varsInput.closest(".ant-form-item");
      expect(varsItem?.textContent).toContain("变量名、映射字段或取值规则无效");
    });
    // 顶部 message.error 提示可见且首个出错字段 varsText 获得焦点
    await waitFor(() => expect(document.body.textContent).toContain("请求参数校验失败"));
    await waitFor(() => expect(document.activeElement).toBe(varsInput));
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(nameInput.value).toBe("bad-vars-rule");
    expect(varsInput.value).toBe("deploy_version\nbad-var");
  });

  it("并列 422（name + variables）同时标红并聚焦首错字段 name；未挂载 rulesetId 422 走顶栏兜底并跳过聚焦到 varsText", async () => {
    let call = 0;
    mountRules(() => {
      call += 1;
      if (call === 1) {
        return Response.json(
          {
            error: {
              code: "VALIDATION_FAILED",
              message: "规则字段校验未通过",
              details: {
                fields: [
                  { field: "name", message: "规则编码不能为空且须由英文、数字、下划线或短横线组成" },
                  { field: "variables", message: "变量列表格式错误" },
                ],
              },
            },
          },
          { status: 422 },
        );
      }
      return Response.json(
        {
          error: {
            code: "VALIDATION_FAILED",
            message: "所属规则集不存在",
            details: {
              fields: [
                { field: "rulesetId", message: "所属规则集不存在" },
                { field: "variables", message: "变量名、映射字段或取值规则无效" },
              ],
            },
          },
        },
        { status: 422 },
      );
    });

    expect(await screen.findByText("基础镜像")).toBeTruthy();
    const editButtons = screen.getAllByRole("button", { name: msg.common.edit });
    fireEvent.click(editButtons[0]);
    const dialog = within(await screen.findByRole("dialog"));

    const nameInput = dialog.getByLabelText(msg.delivery.rules.nameEn) as HTMLInputElement;
    const varsInput = dialog.getByLabelText(msg.delivery.rules.vars) as HTMLTextAreaElement;
    fireEvent.change(nameInput, { target: { value: "invalid name!" } });
    fireEvent.change(varsInput, { target: { value: "deploy_version" } });

    // 1. 并列 name + variables -> 两个字段均标红，首错聚焦 name，保留草稿
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      expect(nameInput.closest(".ant-form-item")?.textContent).toContain("规则编码不能为空且须由英文、数字、下划线或短横线组成");
      expect(varsInput.closest(".ant-form-item")?.textContent).toContain("变量列表格式错误");
    });
    await waitFor(() => expect(document.activeElement).toBe(nameInput));
    expect(nameInput.value).toBe("invalid name!");

    // 2. rulesetId（表单无对应输入）+ variables -> 顶栏提示 rulesetId 语义且跳过未挂载字段聚焦到 varsText
    fireEvent.change(nameInput, { target: { value: "base-image-v2" } });
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      expect(varsInput.closest(".ant-form-item")?.textContent).toContain("变量名、映射字段或取值规则无效");
      expect(document.body.textContent).toContain("所属规则集不存在");
    });
    await waitFor(() => expect(document.activeElement).toBe(varsInput));
    expect(nameInput.value).toBe("base-image-v2");
    expect(varsInput.value).toBe("deploy_version");
  });
});
