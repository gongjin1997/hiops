import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { MemoryRouter, Route, Routes } from "react-router";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { ReleasesPage } from "../pages/ReleasesPage";

const posts: RequestInit[] = [];
let archived = false;

function mount(permissions = ["release.release:execute", "env.settings:read"]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "tester" } });
  client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: [
    ...permissions, "release.release:read", "ops.record:read", "config.file:read", "node.agent:read",
  ] });
  client.setQueryData(envKeys.list, [{ id: "lab", appId: "shop", name: "南区验证", class: "production" }]);
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App><QueryClientProvider client={client}><ConfirmProvider>
        <MemoryRouter initialEntries={["/lab"]}>
          <Routes><Route path="/:env" element={<ReleasesPage />} /></Routes>
        </MemoryRouter>
      </ConfirmProvider></QueryClientProvider></App>
    </ConfigProvider>,
  );
}

beforeEach(() => {
  posts.length = 0;
  archived = false;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
  vi.stubGlobal("fetch", vi.fn(async (path: string, init: RequestInit) => {
    if (init.method === "POST") {
      posts.push(init);
      return Response.json({ error: { message: "发布未完成" } }, { status: 409 });
    }
    const lists: Record<string, object[]> = {
      applications: [{ id: "order-app", name: "订单应用", disabled: archived, disabledReason: archived ? "应用已归档" : "" }],
      "deployment-targets": [{ id: "east", name: "东区集群", disabled: false, description: "受保护目标" }],
      artifacts: [{ id: "pkg", name: "订单制品", version: "1.0", filename: "sample", size: 12, sha256: "a".repeat(64) }],
      nodes: [{ id: "node", projectId: "lab", name: "样例节点", environment: "east", address: "192.0.2.9" }],
      configs: [{ id: "file", name: "订单配置", environment: "east", version: 2, versionId: "revision" }],
      versions: [{ id: "file", name: "订单配置", environment: "east", content: "", versionId: "revision", version: 2 }],
    };
    const key = new URL(path, "http://localhost").pathname.split("/").pop()!;
    return Response.json({ items: lists[key] ?? [] });
  }));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function choose(name: string, option: string) {
  await waitFor(() => expect(document.getElementById(name)!.hasAttribute("disabled")).toBe(false));
  fireEvent.mouseDown(document.getElementById(name)!);
  fireEvent.click(await screen.findByText(option));
}

it("生产确认后重新核验应用和受保护目标，提交原标识、配置修订与幂等键", async () => {
  mount();
  fireEvent.click(screen.getByText("新建发布"));
  fireEvent.change(document.getElementById("name")!, { target: { value: "样例发布" } });
  await choose("application", "订单应用");
  await choose("environment", "东区集群");
  await choose("artifactId", "订单制品 · 1.0");
  await choose("configId", "订单配置 · 未指定应用");
  await choose("configVersionId", "v2");
  await choose("nodeIds", "样例节点 (192.0.2.9 · east)");
  fireEvent.click(screen.getByText("发起发布"));
  const input = await screen.findByLabelText(/输入环境名称/);
  const modal = within(input.closest('[role="dialog"]')! as HTMLElement);
  const submit = modal.getByRole("button", { name: "发起发布" });
  expect(submit.hasAttribute("disabled")).toBe(true);
  fireEvent.change(input, { target: { value: "南区验证" } });
  archived = true;
  fireEvent.click(submit);
  await modal.findByText("应用已归档");
  expect(posts).toHaveLength(0);
  archived = false;
  // 确认按钮进入加载时，名称输入框也可能连续收到回车。
  fireEvent.keyDown(input, { key: "Enter", keyCode: 13 });
  fireEvent.keyUp(input, { key: "Enter", keyCode: 13 });
  fireEvent.keyDown(input, { key: "Enter", keyCode: 13 });
  await modal.findByText("发布未完成");
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(new Headers(posts[0].headers).get("Idempotency-Key")).toBeTruthy();
  expect(JSON.parse(String(posts[0].body))).toEqual({
    application: "order-app", environment: "east", name: "样例发布", confirmEnvironment: "南区验证",
    artifactId: "pkg", nodeIds: ["node"], configVersionId: "revision",
  });
});

it("缺发布执行权限时不显示新建入口", () => {
  mount(["env.settings:read"]);
  expect(screen.queryByText("新建发布")).toBeNull();
});
