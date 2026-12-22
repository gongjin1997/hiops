import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { authKeys } from "@/lib/auth";
import { adminKeys, type SystemEnvironment } from "../api";
import { EnvEditDrawer } from "../sections/EnvEditDrawer";
import M from "../stageRootMessages.json";

const path = "/api/v1/system/environments";
const defaultRoot = "/var/lib/hiops/stage";
const env: SystemEnvironment = {
  id: "env/42",
  appId: "demo",
  role: "admin",
  name: "研发",
  class: "development",
  description: "原说明",
  selected: false,
  defaultTarget: "development",
  localDeploymentParameters: false,
  protected: false,
  maintenanceReadOnly: false,
  changeApprovalRequired: false,
  legacyDelivery: false,
  stageRoot: "/srv/stage",
  revision: 8,
};
const write = "system.environment:write";
const grants = (allowed = true) => {
  const permissions = ["system.environment:read", ...(allowed ? [write] : [])];
  return { environmentId: "active", platformPermissions: permissions, permissions };
};
const actor = { user: { id: "demo", subjectType: "user" } };
const field = (name: string) => document.getElementById(name) as HTMLInputElement;
const change = (name: string, value: string) => fireEvent.change(field(name), { target: { value } });
const root = (value: string) => change("stageRoot", value);
const click = (name: string) => fireEvent.click(screen.getByText(name, { exact: true }));
const ok = (patch: Partial<SystemEnvironment> = {}, status = 200) =>
  Response.json({ ...env, revision: 9, ...patch }, { status });
const error = (status: number, message = "private-error", details: object = {}) =>
  Response.json({ error: { message, details } }, { status });
function deferred() {
  let resolve!: (r: Response) => void;
  const promise = new Promise<Response>((r) => {
    resolve = r;
  });
  return { resolve, promise };
}
let client: QueryClient;
const extra: string[] = [];
beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, actor);
  client.setQueryData(authKeys.navigation(""), grants());
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  client.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  expect(extra.splice(0)).toEqual([]);
});
function mount(replies: (Response | Promise<Response>)[] = [], editing: SystemEnvironment | null = env) {
  const onClose = vi.fn(),
    calls: { method: string; target: string; body?: Record<string, unknown> }[] = [];
  vi.stubGlobal("fetch", async (target: string, init: RequestInit) => {
    const method = init.method ?? "GET";
    calls.push({ method, target, body: init.body ? JSON.parse(String(init.body)) : undefined });
    if (!replies.length || !target.startsWith(path)) {
      extra.push(method + " " + target);
      return error(400);
    }
    return replies.shift();
  });
  const page = (target: SystemEnvironment | null) => (
    <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
      <App>
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <EnvEditDrawer open editing={target} onClose={onClose} />
          </QueryClientProvider>
        </MemoryRouter>
      </App>
    </ConfigProvider>
  );
  const view = render(page(editing));
  return { calls, onClose, switchTo: (target: SystemEnvironment) => view.rerender(page(target)) };
}
async function confirm(name: string) {
  const d = (await screen.findByText(name === M.reload ? M.reloadBody : M.confirmReset, { exact: false })).closest(
    '[role="dialog"]',
  ) as HTMLElement;
  fireEvent.click(await within(d).findByRole("button", { name }));
}
it("标签与提示区分目标节点的安装暂存、平台缓存和交付源，回显原值", () => {
  mount();
  expect(field("stageRoot").value).toBe(env.stageRoot);
  expect(screen.getByText(M.usage, { exact: false })).toBeTruthy();
  expect(screen.getByText(defaultRoot)).toBeTruthy();
});
it.each([
  ["relative", M.absolute],
  ["/", M.root],
  ["////", M.root],
  ["/./", M.root],
  ["/data/../stage", M.unsafe],
  ["/tmp/a..b", M.unsafe],
  ["/tmp/a\\b", M.unsafe],
  ["/tmp/a\0b", M.unsafe],
  ["/" + "x".repeat(256), M.length],
  ["/" + "界".repeat(85) + "/", M.length],
  ["/" + "x".repeat(254) + " /", M.length],
] as const)("不合法路径第 %# 例不请求", async (value, hint) => {
  const { calls } = mount();
  root(value);
  click("保存");
  await screen.findByText(hint);
  expect(calls).toHaveLength(0);
  expect(field("stageRoot").value).toBe(value);
});
it.each(["/" + "界".repeat(85), "/" + "x".repeat(255), "/tmp/路径 a", "/a//b"])("合法路径保留 %s", async (value) => {
  const r = { stageRoot: value };
  const { calls, onClose } = mount([ok(r), ok(r)]);
  root("　" + value + "　");
  click("保存");
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(calls[0].body).toEqual({ revision: 8, stageRoot: value });
});
for (const method of ["POST", "PATCH"] as const) {
  const create = method === "POST";
  const submit = create ? "新建" : "保存";
  function prepare(stageRoot: string) {
    const row = create ? { name: "环境", class: "custom", description: "", revision: 1, stageRoot } : { stageRoot };
    const view = mount([ok(row, create ? 201 : 200), ok(row)], create ? null : env);
    if (create) change("name", "环境");
    return view;
  }
  it.each(["/srv/drop /", "/srv/drop　///", "/srv/drop/ /", "\u0085/srv/drop/\t\u00a0\u0085///　"])(
    method + " 去斜杠后暴露空白第 %# 例，重复提交仍保稿，主动修正后仅写一次并核对",
    async (value) => {
      const fixed = "/srv/drop/fixed";
      const { calls, onClose } = prepare(fixed);
      root(value);
      for (let i = 0; i < 2; i++) {
        await act(async () => click(submit));
        await screen.findByText(M.trailingSpace);
        expect(field("stageRoot").getAttribute("aria-invalid")).toBe("true");
        expect(field("stageRoot").value).toBe(value);
        expect(calls).toHaveLength(0);
        expect(onClose).not.toHaveBeenCalled();
      }
      root(fixed);
      click(submit);
      await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
      expect(calls).toEqual([
        {
          method,
          target: create ? path : path + "/env%2F42",
          body: create
            ? { name: "环境", class: "custom", description: "", localDeploymentParameters: false, stageRoot: fixed }
            : { revision: 8, stageRoot: fixed },
        },
        { method: "GET", target: path + "/env%2F42" },
      ]);
    },
  );
  it.each([
    ["/srv/with space///", "/srv/with space"],
    ["　/srv/demo///　", "/srv/demo"],
    ["\u0085\t/srv/a　b///\u00a0", "/srv/a　b"],
  ])(method + " 合法内外空白与尾斜杠第 %# 例", async (value, expected) => {
    const { calls, onClose } = prepare(expected);
    root(value);
    click(submit);
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(calls.map((c) => c.method)).toEqual([method, "GET"]);
    expect(calls[0].body?.stageRoot).toBe(expected);
  });
}
it("PATCH 只发修改字段、原修订号，尾斜杠归一，等同号 GET 后才关闭", async () => {
  const get = deferred();
  const { calls, onClose } = mount([ok({ stageRoot: "/data/drop" }), get.promise]);
  root(" /data/drop/// ");
  click("保存");
  await waitFor(() => expect(calls).toHaveLength(2));
  expect(calls).toEqual([
    { target: path + "/env%2F42", method: "PATCH", body: { stageRoot: "/data/drop", revision: 8 } },
    { target: path + "/env%2F42", method: "GET" },
  ]);
  expect(onClose).not.toHaveBeenCalled();
  expect(field("stageRoot").disabled).toBe(true);
  await act(async () => get.resolve(ok({ stageRoot: "/data/drop" })));
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(client.getQueryData(adminKeys.env(env.id))).toMatchObject({ stageRoot: "/data/drop", revision: 9 });
});
it("同值不写，改其他字段省略 stageRoot", async () => {
  const { calls, onClose } = mount([ok({ description: "新说明" }), ok({ description: "新说明" })]);
  root(" /srv/stage/ ");
  click("保存");
  await screen.findByText(M.unchanged);
  expect(calls).toHaveLength(0);
  change("description", "新说明");
  click("保存");
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(calls[0].body).toEqual({ description: "新说明", revision: 8 });
});
it("清空提示和取消，保留草稿且不写入", async () => {
  const { calls, onClose } = mount();
  root("");
  await screen.findByText(M.reset, { exact: false });
  click("保存");
  await confirm("取消");
  await waitFor(() => expect(field("stageRoot").disabled).toBe(false));
  expect(field("stageRoot").value).toBe("");
  expect(onClose).not.toHaveBeenCalled();
  expect(calls).toHaveLength(0);
});
it("清空确认后明确空串，读回默认路径", async () => {
  const r = { stageRoot: defaultRoot };
  const { calls, onClose } = mount([ok(r), ok(r)]);
  root("");
  click("保存");
  await confirm(M.confirm);
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(calls).toEqual([
    { method: "PATCH", target: path + "/env%2F42", body: { revision: 8, stageRoot: "" } },
    { method: "GET", target: path + "/env%2F42" },
  ]);
});
it.each(["", " /opt/stage// "])("新建路径 %s 按 POST 201 和详情 GET 200 核实", async (text) => {
  const r = {
    name: "环境",
    description: "",
    revision: 1,
    class: "custom",
    defaultTarget: "default",
    stageRoot: text ? "/opt/stage" : defaultRoot,
  };
  const { calls, onClose } = mount([ok(r, 201), ok(r)], null);
  change("name", "环境");
  if (text) root(text);
  click("新建");
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(calls[0]).toEqual({
    method: "POST",
    target: path,
    body: {
      name: "环境",
      class: "custom",
      description: "",
      localDeploymentParameters: false,
      ...(text ? { stageRoot: "/opt/stage" } : {}),
    },
  });
  expect(calls[1]).toMatchObject({ target: path + "/env%2F42", method: "GET" });
});
it("老服务未返回字段，不把默认目录当作已知值，不写入未改路径或提示成功", async () => {
  const { calls } = mount([ok({ description: "更新", stageRoot: undefined })], { ...env, stageRoot: undefined });
  expect(field("stageRoot").value).toBe("");
  expect(screen.getByText(M.legacy, { exact: false })).toBeTruthy();
  change("description", "更新");
  click("保存");
  await screen.findByText(M.oldResponse);
  expect(calls[0].body).toEqual({ description: "更新", revision: 8 });
  expect(calls).toHaveLength(1);
  expect(screen.queryByText("环境信息已更新")).toBeNull();
});
it.each(["环境已更新，请刷新后重试", "冲突"])("409 保留修改，明确选择后重新读取最新版本 %s", async (text) => {
  const { calls } = mount([error(409, text), ok({ stageRoot: "/srv/fresh", revision: 12 })]);
  root("/data/change");
  click("保存");
  await screen.findByText(M.conflict);
  expect(field("stageRoot").value).toBe("/data/change");
  expect(screen.queryByText("保存")).toBeNull();
  click(M.reload);
  await confirm(M.reload);
  await waitFor(() => expect(field("stageRoot").value).toBe("/srv/fresh"));
  expect(calls.map((c) => c.method)).toEqual(["PATCH", "GET"]);
});
it.each([false, true])("422 兼容服务端说明和字段列表 %s，保留草稿", async (fields) => {
  const { calls } = mount([
    fields
      ? error(422, "private-error", { fields: [{ field: "stageRoot", message: "private-error" }] })
      : error(422, M.absolute),
  ]);
  root("/data/change");
  click("保存");
  await screen.findByText(M.absolute);
  expect(field("stageRoot").value).toBe("/data/change");
  expect(screen.queryByText("private-error")).toBeNull();
  expect(calls).toHaveLength(1);
  root("/valid");
  await waitFor(() => expect(screen.queryByText(M.absolute)).toBeNull());
});
it("重复名称定位名称控件，改正后可提交", async () => {
  const r = { name: "新名" };
  const { calls, onClose } = mount([error(409, M.nameConflict), ok(r), ok(r)]);
  change("name", "重复");
  click("保存");
  await screen.findByText(M.nameConflict);
  change("name", "新名");
  click("保存");
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(calls.map((c) => c.method)).toEqual(["PATCH", "PATCH", "GET"]);
});
it.each([401, 403, 404])("%s 保留拒绝状态且不重放写入", async (status) => {
  const { calls } = mount([error(status)]);
  root("/srv/x");
  click("保存");
  await screen.findByText(status === 404 ? M.missing : M.denied);
  expect(screen.queryByText("保存")).toBeNull();
  expect(calls).toHaveLength(1);
});
it.each(["202", "201", "204", "wrong", "revision", "partial", "path", "missing", "empty", "foreign"])(
  "PATCH 回执异常 %s 不关闭、不读错环境",
  async (mode) => {
    const r = { stageRoot: "/new" };
    const reply =
      mode === "204"
        ? new Response(null, { status: 204 })
        : mode === "partial"
          ? Response.json({ id: env.id, revision: 9, ...r })
          : ok(
              {
                ...r,
                ...(mode === "wrong"
                  ? { id: "other" }
                  : mode === "revision"
                    ? { revision: 10 }
                    : mode === "path"
                      ? { stageRoot: "/wrong" }
                      : mode === "missing"
                        ? { stageRoot: undefined }
                        : mode === "empty"
                          ? { stageRoot: "" }
                          : mode === "foreign"
                            ? { appId: "other" }
                            : {}),
              },
              Number(mode) || 200,
            );
    const { calls, onClose } = mount([reply]);
    root("/new");
    click("保存");
    await screen.findByText(mode === "missing" ? M.oldResponse : M.uncertain);
    expect(calls).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();
    expect(field("stageRoot").disabled).toBe(true);
  },
);
it.each(["wrong", "root", "revision", "missing", "202", "500", "403"])(
  "详情 GET 异常 %s 不报成功不自动重放",
  async (mode) => {
    const r = { stageRoot: "/new" };
    const response =
      mode === "500" || mode === "403"
        ? error(Number(mode))
        : ok(
            {
              ...r,
              ...(mode === "wrong"
                ? { id: "other" }
                : mode === "root"
                  ? { stageRoot: "/bad" }
                  : mode === "revision"
                    ? { revision: 10 }
                    : mode === "missing"
                      ? { stageRoot: undefined }
                      : {}),
            },
            mode === "202" ? 202 : 200,
          );
    const { calls, onClose } = mount([ok(r), response]);
    root("/new");
    click("保存");
    await waitFor(() => expect(screen.queryByText("保存")).toBeNull());
    expect(calls.map((c) => c.method)).toEqual(["PATCH", "GET"]);
    expect(onClose).not.toHaveBeenCalled();
    expect(field("stageRoot").value).toBe("/new");
    expect(screen.queryByText("环境信息已更新")).toBeNull();
  },
);
it("权限来源仅限平台写权，环境设置写权不能替代", () => {
  client.setQueryData(authKeys.navigation(""), {
    platformPermissions: ["system.environment:read"],
    permissions: [write, "env.settings:write"],
  });
  const { calls } = mount();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(calls).toHaveLength(0);
});
it.each(["revoke", "actor", "other", "confirmation"])("切换范围 %s 旧操作不能提交或成功", async (mode) => {
  const slow = deferred();
  const { calls, switchTo } = mount([slow.promise]);
  root(mode === "confirmation" ? "" : "/new");
  click("保存");
  if (mode === "confirmation") await screen.findByText(M.confirmReset);
  else await waitFor(() => expect(calls).toHaveLength(1));
  if (mode === "other") switchTo({ ...env, id: "other" });
  else if (mode === "actor")
    await act(async () => {
      client.setQueryData(authKeys.me, { user: { id: "changed" } });
    });
  else
    await act(async () => {
      client.setQueryData(authKeys.navigation(""), grants(false));
    });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await act(async () => slow.resolve(ok({ stageRoot: "/new" })));
  expect(screen.queryByText("环境信息已更新")).toBeNull();
  expect(calls).toHaveLength(mode === "confirmation" ? 0 : 1);
});
it("连续提交只写一次，回读途中撤权时不写入缓存或提示成功", async () => {
  const slow = deferred();
  const { calls } = mount([ok({ stageRoot: "/new" }), slow.promise]);
  root("/new");
  const form = field("name").closest("form")!;
  for (let i = 0; i < 5; i++) fireEvent.submit(form);
  await waitFor(() => expect(calls).toHaveLength(2));
  await act(async () => {
    client.setQueryData(authKeys.navigation(""), grants(false));
  });
  await waitFor(() => expect(field("name")).toBeNull());
  await act(async () => slow.resolve(ok({ stageRoot: "/new" })));
  expect(calls.map((c) => c.method)).toEqual(["PATCH", "GET"]);
  expect(client.getQueryData(adminKeys.env(env.id))).toBeUndefined();
  expect(screen.queryByText("环境信息已更新")).toBeNull();
});

it("明确清空后回读其他路径，不能提示成功，主动核对只增加 GET", async () => {
  const { calls, onClose } = mount([
    ok({ stageRoot: defaultRoot }),
    ok({ stageRoot: "/elsewhere" }),
    ok({ stageRoot: defaultRoot }),
  ]);
  root("");
  click("保存");
  await confirm(M.confirm);
  await screen.findByText(M.uncertain);
  expect(field("stageRoot").value).toBe("");
  click(M.inspect);
  await screen.findByText(M.checked, { exact: false });
  expect(calls.map((c) => c.method)).toEqual(["PATCH", "GET", "GET"]);
  expect(onClose).not.toHaveBeenCalled();
  expect(screen.queryByText("保存")).toBeNull();
});
it("确认清空时同环境修订已前进，保留输入不写旧号", async () => {
  const { switchTo, calls } = mount();
  root("");
  click("保存");
  await screen.findByText(M.confirmReset);
  switchTo({ ...env, revision: 9 });
  await confirm(M.confirm);
  await screen.findByText(M.conflict);
  expect(calls).toHaveLength(0);
});
it("新建旧版回执缺目录时不能以返回的编号自动读取或重试", async () => {
  const { calls, onClose } = mount([ok({ stageRoot: undefined, revision: 1, name: "新环境" }, 201)], null);
  change("name", "新环境");
  root("/srv/unit");
  click("新建");
  await screen.findByText(M.oldResponse);
  expect(screen.queryByText(M.inspect)).toBeNull();
  expect(calls.map((c) => c.method)).toEqual(["POST"]);
  expect(onClose).not.toHaveBeenCalled();
});
it("仅修改目录不附带原字段的清理或保护设置", async () => {
  const old = { ...env, description: " 不改 ", name: "研发 " };
  const { calls } = mount([error(422, M.absolute)], old);
  root("/data/new");
  click("保存");
  await screen.findByText(M.absolute);
  expect(calls[0].body).toEqual({ stageRoot: "/data/new", revision: 8 });
});
it.each([0, -1, 1.5, NaN, undefined])("旧修订号无效 %s 禁止无版本提交", async (n) => {
  const { calls } = mount([], { ...env, revision: n as number });
  expect(field("stageRoot").disabled).toBe(true);
  expect(screen.queryByText("保存")).toBeNull();
  fireEvent.submit(field("stageRoot").closest("form")!);
  await act(async () => {});
  expect(calls).toHaveLength(0);
});
