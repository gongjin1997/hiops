// 制品规则列表展示与结构化变量编辑回归测试：内置规则优先展示已有中文名，变量以结构化控件回显/增删/保存且不丢既有字段，非法值精确标红、保留输入并首错聚焦。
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
const R = msg.delivery.rules;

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
            variables: [
              { varname: "deploy_version", mapfield: "version", scope: "version", vendorTag: "keep-me" },
              { varname: "image_name", mapfield: "pathname", splitrule: "/ :,1", scope: "package" },
            ],
          },
          {
            id: "r-custom",
            rulesetId: "rs-1",
            name: "custom-bundle",
            nameCn: "",
            storageRule: "{deploy_version}/custom/{service_name}/",
            registryRule: "",
            variables: [],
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

describe("制品规则列表展示与结构化变量编辑", () => {
  it("内置规则仅展示中文名、参数列展示真实 varname，编辑抽屉以结构化控件无损回显且不出现 JSON 文本框", async () => {
    const { container } = mountRules();

    expect(await screen.findByText("基础镜像")).toBeTruthy();
    const builtinCell = screen.getByText("基础镜像");
    expect(builtinCell.getAttribute("title")).toBe("基础镜像（Base Image）");
    expect(container.textContent).not.toContain("Base Image");
    expect(screen.getByText("deploy_version、image_name")).toBeTruthy();

    expect(screen.getByText("custom-bundle")).toBeTruthy();
    expect(screen.getByText("{deploy_version}/backend/deployment/runtimes/")).toBeTruthy();
    expect(screen.getByText("{repo}/{orga}/{image_name}:{image_version}")).toBeTruthy();

    const searchInput = screen.getByPlaceholderText(R.ruleSearch);
    fireEvent.change(searchInput, { target: { value: "Base Image" } });
    await waitFor(() => expect(screen.queryByText("custom-bundle")).toBeNull());
    expect(screen.getByText("基础镜像")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: msg.common.edit }));
    const dialogEl = await screen.findByRole("dialog");
    const dialog = within(dialogEl);
    expect(dialog.getByDisplayValue("Base Image")).toBeTruthy();
    expect(dialog.getByDisplayValue("基础镜像")).toBeTruthy();
    expect(dialog.getByDisplayValue("{deploy_version}/backend/deployment/runtimes/")).toBeTruthy();
    // 结构化回显：无 textarea，两项变量的 varname / mapfield / splitrule 均精确展开
    expect(dialogEl.querySelector("textarea")).toBeNull();
    expect(dialog.getByDisplayValue("deploy_version")).toBeTruthy();
    expect(dialog.getByDisplayValue("version")).toBeTruthy();
    expect(dialog.getByDisplayValue("image_name")).toBeTruthy();
    expect(dialog.getByDisplayValue("pathname")).toBeTruthy();
    expect(dialog.getByDisplayValue("/ :,1")).toBeTruthy();
  });

  it("支持空数组新建、结构化非空变量新建，以及编辑增删时无损保留既有 scope 与扩展字段", async () => {
    const writes: { method: string; path: string; body: unknown }[] = [];
    mountRules((method, pathname, body) => {
      writes.push({ method, path: pathname, body });
      return Response.json({ id: "r-saved", ...(body as Record<string, unknown>) }, { status: method === "POST" ? 201 : 200 });
    });

    expect(await screen.findByText("基础镜像")).toBeTruthy();

    // 1. 新建空变量规则 -> 提交 variables: []
    fireEvent.click(screen.getByRole("button", { name: R.newRule }));
    let dialog = within(await screen.findByRole("dialog"));
    fireEvent.change(dialog.getByLabelText(R.nameEn), { target: { value: "empty-vars-rule" } });
    fireEvent.change(dialog.getByLabelText(R.nameCn), { target: { value: "空变量规则" } });
    fireEvent.change(dialog.getByLabelText(R.storePath), { target: { value: "static/pkg/" } });
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0].method).toBe("POST");
    expect(writes[0].body).toEqual({
      rulesetId: "rs-1",
      name: "empty-vars-rule",
      nameCn: "空变量规则",
      storageRule: "static/pkg/",
      registryRule: "",
      variables: [],
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // 2. 新建带结构化变量的规则 -> 提交 ruleVariables 对象数组
    fireEvent.click(screen.getByRole("button", { name: R.newRule }));
    dialog = within(await screen.findByRole("dialog"));
    fireEvent.change(dialog.getByLabelText(R.nameEn), { target: { value: "struct-vars-rule" } });
    fireEvent.change(dialog.getByLabelText(R.nameCn), { target: { value: "结构化变量规则" } });
    fireEvent.change(dialog.getByLabelText(R.storePath), { target: { value: "{deploy_version}/{service_name}/" } });

    fireEvent.click(dialog.getByRole("button", { name: R.varAdd }));
    fireEvent.click(dialog.getByRole("button", { name: R.varAdd }));
    const varNames = dialog.getAllByLabelText(R.varName) as HTMLInputElement[];
    const mapFields = dialog.getAllByLabelText(R.varMapField) as HTMLInputElement[];
    const splitRules = dialog.getAllByLabelText(R.varSplitRule) as HTMLInputElement[];
    fireEvent.change(varNames[0], { target: { value: "deploy_version" } });
    fireEvent.change(mapFields[0], { target: { value: "version" } });
    fireEvent.change(varNames[1], { target: { value: "service_name" } });
    fireEvent.change(mapFields[1], { target: { value: "path" } });
    fireEvent.change(splitRules[1], { target: { value: "/,0" } });

    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(2));
    expect(writes[1].body).toEqual({
      rulesetId: "rs-1",
      name: "struct-vars-rule",
      nameCn: "结构化变量规则",
      storageRule: "{deploy_version}/{service_name}/",
      registryRule: "",
      variables: [
        { varname: "deploy_version", mapfield: "version" },
        { varname: "service_name", mapfield: "path", splitrule: "/,0" },
      ],
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // 3. 编辑已有规则：保留第 1 项既有 scope + vendorTag，删除第 2 项，新增第 3 项 -> PUT 完整保留有效字段
    const editButtons = screen.getAllByRole("button", { name: msg.common.edit });
    fireEvent.click(editButtons[0]);
    dialog = within(await screen.findByRole("dialog"));
    await waitFor(() => expect(dialog.getByDisplayValue("deploy_version")).toBeTruthy());

    fireEvent.click(dialog.getByRole("button", { name: R.varRemove(2, "image_name") }));
    await waitFor(() => expect(dialog.queryByDisplayValue("image_name")).toBeNull());

    fireEvent.click(dialog.getByRole("button", { name: R.varAdd }));
    const editedVarNames = dialog.getAllByLabelText(R.varName) as HTMLInputElement[];
    const editedMapFields = dialog.getAllByLabelText(R.varMapField) as HTMLInputElement[];
    const editedSplitRules = dialog.getAllByLabelText(R.varSplitRule) as HTMLInputElement[];
    fireEvent.change(editedVarNames[1], { target: { value: "image_version" } });
    fireEvent.change(editedMapFields[1], { target: { value: "pathname" } });
    fireEvent.change(editedSplitRules[1], { target: { value: ":,1" } });

    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(3));
    expect(writes[2].method).toBe("PUT");
    expect(writes[2].path).toContain("/artifact-rules/r-builtin");
    expect(writes[2].body).toEqual({
      rulesetId: "rs-1",
      name: "Base Image",
      nameCn: "基础镜像",
      storageRule: "{deploy_version}/backend/deployment/runtimes/",
      registryRule: "{repo}/{orga}/{image_name}:{image_version}",
      variables: [
        { vendorTag: "keep-me", varname: "deploy_version", mapfield: "version", scope: "version" },
        { varname: "image_version", mapfield: "pathname", splitrule: ":,1" },
      ],
    });
  });

  it("变量必填空值本地阻断并聚焦，后端 variables 422 精确标红到出错子字段（mapfield / splitrule）并保留输入（G05）", async () => {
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
    fireEvent.click(screen.getByRole("button", { name: R.newRule }));
    const dialog = within(await screen.findByRole("dialog"));

    const nameInput = dialog.getByLabelText(R.nameEn) as HTMLInputElement;
    const nameCnInput = dialog.getByLabelText(R.nameCn) as HTMLInputElement;
    const storageInput = dialog.getByLabelText(R.storePath) as HTMLInputElement;
    fireEvent.change(nameInput, { target: { value: "bad-vars-rule" } });
    fireEvent.change(nameCnInput, { target: { value: "变量测试规则" } });
    fireEvent.change(storageInput, { target: { value: "{deploy_version}/pkg/" } });

    // 1. 添加两行变量：第 1 行有效，第 2 行 mapfield 留空 -> 本地校验标红并聚焦，零请求且保留输入
    fireEvent.click(dialog.getByRole("button", { name: R.varAdd }));
    fireEvent.click(dialog.getByRole("button", { name: R.varAdd }));
    const varNames = dialog.getAllByLabelText(R.varName) as HTMLInputElement[];
    const mapFields = dialog.getAllByLabelText(R.varMapField) as HTMLInputElement[];
    const splitRules = dialog.getAllByLabelText(R.varSplitRule) as HTMLInputElement[];

    fireEvent.change(varNames[0], { target: { value: "deploy_version" } });
    fireEvent.change(mapFields[0], { target: { value: "version" } });
    fireEvent.change(varNames[1], { target: { value: "service_name" } });
    fireEvent.change(mapFields[1], { target: { value: "   " } });

    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      expect(mapFields[1].closest(".ant-form-item")?.className).toContain("ant-form-item-has-error");
    });
    expect(writes).toHaveLength(0);
    expect(varNames[1].value).toBe("service_name");
    await waitFor(() => expect(document.activeElement).toBe(mapFields[1]));

    // 2. 第 2 行填入非法 mapfield 提交 -> 命中后端 422 variables，精确标红到第 2 行 mapfield、顶栏提示可见、保留草稿并聚焦
    fireEvent.change(mapFields[1], { target: { value: "bad/field" } });
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0].body).toMatchObject({
      rulesetId: "rs-1",
      name: "bad-vars-rule",
      variables: [
        { varname: "deploy_version", mapfield: "version" },
        { varname: "service_name", mapfield: "bad/field" },
      ],
    });
    await waitFor(() => {
      expect(mapFields[1].closest(".ant-form-item")?.textContent).toContain("变量名、映射字段或取值规则无效");
      expect(document.body.textContent).toContain("请求参数校验失败");
    });
    await waitFor(() => expect(document.activeElement).toBe(mapFields[1]));
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(mapFields[1].value).toBe("bad/field");

    // 3. 修正 mapfield 但第 1 行 splitrule 超 128 字符 -> 精确标红并聚焦第 1 行 splitrule
    fireEvent.change(mapFields[1], { target: { value: "path" } });
    const tooLongSplit = "x".repeat(129);
    fireEvent.change(splitRules[0], { target: { value: tooLongSplit } });
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));

    await waitFor(() => expect(writes).toHaveLength(2));
    await waitFor(() => {
      expect(splitRules[0].closest(".ant-form-item")?.textContent).toContain("变量名、映射字段或取值规则无效");
    });
    await waitFor(() => expect(document.activeElement).toBe(splitRules[0]));
    expect(splitRules[0].value).toBe(tooLongSplit);
  });

  it("并列 422（name + variables）首错聚焦 name；未挂载 rulesetId + variables 跳过聚焦到出错变量项；空列表 variables 422 标红并聚焦添加按钮", async () => {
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
                  { field: "variables", message: "变量名、映射字段或取值规则无效" },
                ],
              },
            },
          },
          { status: 422 },
        );
      }
      if (call === 2) {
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
      }
      return Response.json(
        {
          error: {
            code: "VALIDATION_FAILED",
            message: "变量列表格式错误",
            details: {
              fields: [{ field: "variables", message: "变量列表格式错误" }],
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
    await waitFor(() => expect(dialog.getByDisplayValue("deploy_version")).toBeTruthy());

    const nameInput = dialog.getByLabelText(R.nameEn) as HTMLInputElement;
    const varNames = dialog.getAllByLabelText(R.varName) as HTMLInputElement[];
    fireEvent.change(nameInput, { target: { value: "invalid name!" } });
    fireEvent.change(varNames[0], { target: { value: "bad var!" } });

    // 1. 并列 name + variables -> 两处同时标红，首错聚焦 name，保留草稿
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      expect(nameInput.closest(".ant-form-item")?.textContent).toContain("规则编码不能为空且须由英文、数字、下划线或短横线组成");
      expect(varNames[0].closest(".ant-form-item")?.textContent).toContain("变量名、映射字段或取值规则无效");
    });
    await waitFor(() => expect(document.activeElement).toBe(nameInput));
    expect(nameInput.value).toBe("invalid name!");
    expect(varNames[0].value).toBe("bad var!");

    // 2. rulesetId（表单无对应输入）+ variables -> 顶栏提示 rulesetId 且跳过未挂载字段聚焦到出错变量 varNames[0]
    fireEvent.change(nameInput, { target: { value: "base-image-v2" } });
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      expect(varNames[0].closest(".ant-form-item")?.textContent).toContain("变量名、映射字段或取值规则无效");
      expect(document.body.textContent).toContain("所属规则集不存在");
    });
    await waitFor(() => expect(document.activeElement).toBe(varNames[0]));

    // 3. 删除所有变量后空列表收到 variables 422 -> 显示列表级错误并聚焦「添加变量」按钮
    fireEvent.click(dialog.getByRole("button", { name: R.varRemove(2, "image_name") }));
    fireEvent.click(dialog.getByRole("button", { name: R.varRemove(1, "bad var!") }));
    await waitFor(() => expect(dialog.queryAllByLabelText(R.varName)).toHaveLength(0));

    const addButton = dialog.getByRole("button", { name: R.varAdd });
    fireEvent.click(dialog.getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      expect(dialog.getByRole("alert").textContent).toContain("变量列表格式错误");
    });
    await waitFor(() => expect(document.activeElement).toBe(addButton));
  });
});
