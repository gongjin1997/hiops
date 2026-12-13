import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { EnrollDrawer } from "../sections/EnrollDrawer";

const prefill = { name: "sample", address: "192.0.2.50", nodeId: "sample-node" };
const target = { name: "联调目标", id: "target-01", disabled: false };
const posts: unknown[] = [];

function mount() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.navigation("lab"), { permissions: ["node.agent:write", "env.settings:read"] });
  const view = () => (
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App><QueryClientProvider client={client}>
        <EnrollDrawer env="lab" open prefill={{ ...prefill }} onClose={vi.fn()} />
      </QueryClientProvider></App>
    </ConfigProvider>
  );
  const { rerender } = render(view());
  return () => rerender(view());
}

beforeEach(() => {
  posts.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
  vi.stubGlobal("fetch", vi.fn(async (path: string, init: RequestInit) => {
    if (init.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      return Response.json({ error: { message: "登记冲突" } }, { status: 409 });
    }
    return Response.json({ items: path.includes("/deployment-targets") ? [target] : [] });
  }));
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("接入主机必须选择部署目标，不能提交预置值", async () => {
  mount();
  expect(screen.getByRole("combobox")).toBeTruthy();
  fireEvent.click(screen.getByText("生成接入凭证"));
  await screen.findByText("请选择部署目标");
  expect(posts).toHaveLength(0);
});

it("保留预填节点，刷新和提交失败后仍保留编辑内容与选中名称", async () => {
  const refresh = mount();
  fireEvent.change(screen.getByDisplayValue(prefill.name), { target: { value: "sample-new" } });
  fireEvent.mouseDown(screen.getByRole("combobox"));
  fireEvent.click(await screen.findByText(target.name));
  refresh();
  fireEvent.click(screen.getByText("生成接入凭证"));
  await screen.findByText("登记冲突");
  await waitFor(() => expect(posts).toEqual([{ ...prefill, name: "sample-new", environment: target.id }]));
  expect(screen.getByDisplayValue("sample-new")).toBeTruthy();
  expect(screen.getAllByText(target.name).length).toBeGreaterThan(0);
});
