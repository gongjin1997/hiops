import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { ConnectionChoice } from "../sections/StepCandidates";

const env = "lab +一区";
const read = "deploy.template:read",
  view = "env.settings:read",
  write = "env.settings:write";
const full = [read, view, write];
const results = (items: unknown[] = [], nextCursor = "") => Response.json({ items, nextCursor });
const error = (status: number) => Response.json({ error: { code: "ERROR", message: "拒绝" } }, { status });
const entry = () => screen.queryByRole("link", { name: "去登记" });
const input = () => screen.getByRole("combobox", { name: "数据库连接" });
const requests: URL[] = [];
function mount(reply: (url: URL) => Response | Promise<Response>, permissions = full, disabled = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const access = (grants: string[], environmentId = env) =>
    client.setQueryData(authKeys.navigation(env), { permissions: grants, environmentId });
  access(permissions);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input, "http://local");
      requests.push(url);
      return reply(url);
    }),
  );
  const selected = vi.fn();
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <QueryClientProvider client={client}>
        <ConnectionChoice env={env} value="prior" onSelect={selected} disabled={disabled} />
      </QueryClientProvider>
    </ConfigProvider>,
  );
  fireEvent.mouseDown(input());
  return { access, selected };
}

beforeEach(() => {
  requests.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  const methods = vi.mocked(fetch).mock.calls.map(([, init]) => init?.method);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(methods.every((method) => method === "GET")).toBe(true);
  expect(
    requests.every(
      (u) => u.pathname === "/api/v1/environments/" + encodeURIComponent(env) + "/database-connections/candidates",
    ),
  ).toBe(true);
});

it("有权且确无候选时给出隔离新标签页，刷新后仅显式选择才改连接名称", async () => {
  const { selected } = mount(() => (requests.length === 1 ? results() : results([{ id: "ref", name: "order-db" }])));
  const link = await screen.findByRole("link", { name: "去登记" });
  expect(link.getAttribute("href")).toBe(
    "/console/admin/environments/lab%20%2B%E4%B8%80%E5%8C%BA/database-connections",
  );
  expect(link.getAttribute("target")).toBe("_blank");
  expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  fireEvent.click(screen.getByRole("button", { name: "刷新连接" }));
  const next = await screen.findByTitle("order-db");
  expect(entry()).toBeNull();
  expect(selected).not.toHaveBeenCalled();
  fireEvent.click(next);
  expect(selected.mock.calls).toEqual([["order-db"]]);
  expect(requests).toHaveLength(2);
});

it.each([[read], [read, view], [read, write]].map((permissions) => ({ permissions })))(
  "设置权限不足时只显示联系提示 $permissions",
  async ({ permissions }) => {
    mount(() => results(), permissions);
    await screen.findByText(/联系环境管理员/);
    expect(entry()).toBeNull();
  },
);
it("候选权限缺失与禁用状态不读连接", async () => {
  const { access } = mount(() => results(), [view, write]);
  await screen.findByText(/没有权限读取/);
  act(() => {
    access(full, "other");
  });
  expect(entry()).toBeNull();
  expect(requests).toHaveLength(0);
});
it("只读不加载或展示登记", () => {
  mount(() => results(), full, true);
  expect(entry()).toBeNull();
  expect(requests).toHaveLength(0);
});
it("搜索无结果不推断为环境尚未登记，含禁用项也不显示入口", async () => {
  mount((u) => (u.searchParams.get("q") ? results() : results([{ name: "不可用", disabled: true }])));
  await screen.findByTitle("不可用");
  expect(entry()).toBeNull();
  fireEvent.change(input(), { target: { value: "unknown" } });
  await screen.findByText("未找到匹配的选项");
  expect(entry()).toBeNull();
});
it("有后续游标的空页不允许去登记", async () => {
  mount(() => results([], "more"));
  await screen.findByText("加载更多");
  expect(entry()).toBeNull();
});
it("拒绝读取不冒充空列表", async () => {
  mount(() => error(403));
  await screen.findByText(/没有权限读取/);
  expect(entry()).toBeNull();
  expect(screen.queryByText("重试")).toBeNull();
});
it("异常和残缺回执只允许重试，刷新拒绝后收回入口", async () => {
  const answers = [error(503), Response.json({}), results(), error(403)];
  mount(() => answers.shift()!);
  for (let n = 1; n <= 2; n++) {
    await screen.findByText("读取失败");
    expect(entry()).toBeNull();
    fireEvent.click(screen.getByText("重试"));
    await waitFor(() => expect(requests).toHaveLength(n + 1));
  }
  await screen.findByRole("link", { name: "去登记" });
  fireEvent.click(screen.getByText("刷新连接"));
  await screen.findByText(/没有权限读取/);
  expect(entry()).toBeNull();
});
it("迟回前撤销写权限后不出现登记链接", async () => {
  let finish!: (res: Response) => void;
  const delayed = new Promise<Response>((resolve) => {
    finish = resolve;
  });
  const { access } = mount(() => delayed);
  await waitFor(() => expect(requests).toHaveLength(1));
  expect(entry()).toBeNull();
  act(() => {
    access([read, view]);
    finish(results());
  });
  await screen.findByText(/联系环境管理员/);
  expect(entry()).toBeNull();
});
