import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { Component } from "../../routes";
import { ConfirmProvider } from "@/foundation";

const read = "deploy.template:read";
const list = (env: string) => "/api/v1/environments/" + env + "/deploy/templates?page=1&pageSize=20";
const wire = (id: string, updatedByName?: unknown, other = {}) => ({
  id,
  name: "模板" + id,
  version: "v2",
  revision: "r2",
  deployCount: 5,
  updatedByName,
  createdBy: "创建用户",
  updatedBy: "原始编号",
  username: "login-example",
  updatedAt: "2026-04-01T10:15:00Z",
  ...other,
});
const calls: string[] = [];
function mount(source: (env: string) => Response | Promise<Response>, permissions = [read]) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(authKeys.me, { user: { id: "u", name: "当前登录人" } });
  client.setQueryData(envKeys.list, [
    { id: "a", appId: "one" },
    { id: "b", appId: "two" },
  ]);
  for (const env of ["a", "b"]) client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      calls.push(input);
      if (input.endsWith("/run-groups?page=1&pageSize=20")) return Response.json({ items: [] });
      return source(input.split("/")[4]);
    }),
  );
  const router = createMemoryRouter([{ path: "/console/env/:env/apps/*", element: <Component /> }], {
    initialEntries: ["/console/env/a/apps/templates"],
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
  return { router, client };
}
const cell = (id: string, title = "最后更新人") => {
  const index = screen.getAllByRole("columnheader").findIndex((th) => th.textContent === title);
  expect(index).toBeGreaterThan(0);
  return within(screen.getByText("模板" + id).closest("tr")!).getAllByRole("cell")[index];
};
beforeEach(() => {
  calls.length = 0;
  // 这一列默认收起（1280 宽放不下全部列），测的是用户在列设置里打开它之后的内容
  localStorage.setItem("hiops.pref.table.apps.templates", JSON.stringify({ columns: { updatedByName: true } }));
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  const methods = vi.mocked(fetch).mock.calls.map(([, init]) => init?.method);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(methods.every((m) => m === "GET")).toBe(true);
  expect(calls.every((u) => /\/deploy\/(templates|run-groups)\?page=1&pageSize=20$/.test(u))).toBe(true);
});

it("只显示列表给出的当前版本姓名，重名不附账号，保留部署次数与更新时间", async () => {
  mount(() =>
    Response.json({
      items: [wire("甲", " 林小明 "), wire("乙", "林小明", { deployCount: 0 }), wire("丙", "Alex Chen")],
    }),
  );
  await screen.findByText("模板甲");
  expect(screen.getAllByText("林小明")).toHaveLength(2);
  expect(cell("甲").textContent).toBe("林小明");
  expect(cell("乙").textContent).toBe("林小明");
  expect(cell("丙").textContent).toBe("Alex Chen");
  expect(cell("甲", "部署次数").textContent).toBe("5");
  expect(cell("乙", "部署次数").textContent).toBe("0");
  expect(cell("甲").nextElementSibling).toBe(cell("甲", "更新时间"));
  expect(cell("甲", "更新时间").querySelector("time")).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/创建用户|原始编号|login-example|当前登录人/);
});
it("旧端、空值、类型异常与内部编号不进姓名或悬停提示", async () => {
  const missing = [
    undefined,
    null,
    true,
    [],
    {},
    42,
    "",
    "　 ",
    "\u200B",
    "9".repeat(32),
    "A7".repeat(16),
    "成员 " + "ef".repeat(16),
    "12345678-1234-1234-1234-123456789abc",
    "123456",
    "A\u202eB",
  ];
  const items = missing.map((value, i) =>
    wire(String(i), value, {
      createBy: "旧创建人",
      lastUpdateBy: "历史账号",
      parent: { updatedByName: "父记录" },
      versions: [{ updatedByName: "历史记录" }],
    }),
  );
  mount(() => Response.json({ items }));
  await screen.findByText("模板0");
  for (const row of items) expect(cell(row.id).textContent).toBe("未知");
  expect(document.body.innerHTML).not.toMatch(
    /旧创建人|历史账号|父记录|历史记录|创建用户|login-example|当前登录人|A7A7A7A7|12345678-/,
  );
});
it("环境或版本证据矛盾及无有效版本一律未知", async () => {
  const items = [{ envId: "b" }, { version: "" }, { currentVersion: "v1" }, { current: false }, { version: ".." }].map(
    (extra, i) => wire(String(i), "不应展示", extra),
  );
  mount(() => Response.json({ items }));
  await screen.findByText("模板0");
  for (const row of items) expect(cell(row.id).textContent).toBe("未知");
  expect(screen.queryByText("不应展示")).toBeNull();
});
it("本模板版本切换时不沿用之前姓名，未请求历史与用户目录", async () => {
  let selection = wire("A", "当前姓名");
  mount(() => Response.json({ items: [selection] }));
  await screen.findByText("当前姓名");
  selection = wire("A", undefined, { version: "v3", previous: { updatedByName: "旧姓名" } });
  fireEvent.click(screen.getByRole("button", { name: "刷新" }));
  await screen.findByText("v3");
  expect(cell("A").textContent).toBe("未知");
  expect(calls.filter((s) => s === list("a"))).toHaveLength(2);
});
it("切环境时同编号的慢响应不能改写新环境，撤权后移除姓名", async () => {
  let done!: (value: Response) => void;
  const delayed = new Promise<Response>((resolve) => (done = resolve));
  const { client, router } = mount((env) =>
    env === "a" ? delayed : Response.json({ items: [wire("A", "乙区成员")] }),
  );
  await waitFor(() => expect(calls).toContain(list("a")));
  await act(async () => {
    await router.navigate("/console/env/b/apps/templates");
  });
  await screen.findByText("乙区成员");
  await act(async () => {
    done(Response.json({ items: [wire("A", "甲区成员")] }));
    await delayed;
  });
  expect(cell("A").textContent).toBe("乙区成员");
  act(() => {
    client.setQueryData(authKeys.navigation("b"), { environmentId: "b", permissions: [] });
  });
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(document.body.textContent).not.toMatch(/乙区成员|甲区成员/);
});
it("无模板读权限不发列表请求", async () => {
  mount(() => Response.json({ items: [wire("A", "不可见")] }), []);
  await screen.findByRole("button", { name: "回到运维总览" });
  expect(calls).toEqual([]);
});
it("200 行不增加请求", async () => {
  mount(() => Response.json({ items: Array.from({ length: 200 }, (_, i) => wire(String(i), "成员" + i)) }));
  await screen.findByText("成员199", {}, { timeout: 5000 });
  expect(calls.sort()).toEqual([list("a")]);
});
