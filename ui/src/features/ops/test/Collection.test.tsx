import { webcrypto } from "node:crypto";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { opsKeys, type KernelRun } from "../api";
import { collectionRows, validCollectionPath, validCollectionUser, validHosts } from "../collection";
import { Component } from "../routes";
import T from "../i18n/zh-CN/collect.json";

const base = "/api/v1/environments/lab";
const page = "/console/env/lab/ops/";
const path = "/opt/hiops/files/demo.txt";
const read = "ops.record:read";
const execute = "ops.collect:execute";
const candidate = { id: "svc", name: "值班" };
const file = {
  size: 3, sha256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
  download: base + "/ops/file-collect/r/targets/t/download", expiresAt: new Date(Date.now() + 60_000).toISOString(),
};
function run(status = "succeeded", output: unknown = file): KernelRun {
  return {
    id: "r", envId: "lab", name: "样例", createdAt: new Date().toISOString(), kind: "ops_job",
    actor: "owner", actorType: "user", status,
    steps: [{ id: "s", stepKey: "file-collect", executorType: "opsFileCollect", runId: "r", status, name: "收集",
      input: { hosts: ["demo"] }, targets: [{ id: "t", runId: "r", stepId: "s", status, targetKind: "host",
        targetKey: "demo", attemptCount: 1, maxAttempts: 1, output }] }],
  };
}

const hosts = Array.from({ length: 200 }, (_, i) => "host-" + i);
it("用户名、主机数量、重复与字节上限和收发工作区严格对齐", () => {
  expect(validHosts(hosts)).toBe(true);
  for (const h of [[], [...hosts, "last"], ["a", "a"], [" a"], ["中".repeat(43)], ["h\n2"]]) expect(validHosts(h)).toBe(false);
  for (const user of ["root", "", "svc ", "a/b", "2x", "a".repeat(65)]) expect(validCollectionUser(user)).toBe(false);
  for (const user of ["_ops-1.a", "a".repeat(64)]) expect(validCollectionUser(user)).toBe(true);
  const root = "/opt/hiops/files/";
  for (const p of ["", ".a", "a/../b", "a//b", "a/", " a", "a /b", "a ", "a\u0000", "a\u009f", "a\\b", "a:b", "a%2fb", "a?", "a*", "a[b]"]) {
    expect(validCollectionPath(root + p), p).toBe(false);
  }
  expect(validCollectionPath("/var/log/demo")).toBe(false);
  expect(validCollectionPath("/opt/hiops/files2/a")).toBe(false);
  const limit = root + "中".repeat(335) + ".a";
  expect(validCollectionPath(limit)).toBe(true);
  expect(validCollectionPath(limit + "x")).toBe(false);
});

it("回执到期日按原始日期核对闰日、跨时区和非法日期", () => {
  const receipt = (expiresAt: string) => collectionRows("lab", "r", run("succeeded", { ...file, expiresAt }))[0].file;
  for (const date of ["2096-02-29T00:05:00+14:00", "2099-12-31T23:59:59.123456789-08:00"]) {
    expect(receipt(date)?.expiresAt).toBe(date);
  }
  for (const date of ["2100-02-29T23:00:00Z", "2099-04-31T08:00:00+09:00", "2099-13-01T00:00:00Z"]) {
    expect(receipt(date)).toBeUndefined();
  }
});

it("只认目标 output 与当前环境、执行和逐机绑定，不信任其他路径或异常元数据", () => {
  const results = (x: KernelRun) => collectionRows("lab", "r", x);
  expect(results(run())[0].file?.sha256).toBe(file.sha256);
  for (const changes of [
    { size: 0 }, { size: 1024 ** 3 + 1 }, { size: 0.3 }, { size: "3" }, { sha256: "z".repeat(64) },
    { expiresAt: "2099" }, { expiresAt: "x" }, { expiresAt: "2099-02-30T10:35:59Z" }, { download: "https://invalid.example/" },
    { download: file.download + "?x" }, { download: file.download.replace("lab", "other") },
    { download: file.download.replace("/t/", "/other/") },
  ]) expect(results(run("succeeded", { ...file, ...changes }))[0].file).toBeUndefined();
  for (const status of ["running", "pending", "failed", "cancelled", "unconfirmed", "manual_intervention", "skipped", "other"]) {
    expect(results(run(status))[0].file).toBeUndefined();
  }
  for (const changes of [{ id: "other" }, { envId: "other" }, { kind: "release" }]) expect(results({ ...run(), ...changes })).toEqual([]);
  for (const changes of [{ runId: "other" }, { stepId: "other" }, { targetKey: "other" }, { targetKind: "external" }, { id: ".." }]) {
    const r = run();
    Object.assign(r.steps![0].targets![0], changes);
    expect(results(r)).toEqual([]);
  }
  const duplicated = run();
  const step = duplicated.steps![0];
  step.input = { hosts: ["demo", "b"] };
  step.targets!.push({ ...step.targets![0], targetKey: "b" });
  expect(results(duplicated)).toEqual([]);
  step.targets![1].id = "t2";
  step.targets![1].status = "failed";
  duplicated.status = "failed";
  expect(results(duplicated).map(row => !!row.file)).toEqual([true, false]);
});

type Options = {
  detail?: KernelRun; prod?: boolean; actor?: string; subject?: string; permissions?: string[];
  verify?: (signal: AbortSignal) => Response | Promise<Response>;
  post?: () => Response | Promise<Response>;
  download?: (signal: AbortSignal) => Response | Promise<Response>;
};
function mount(opts: Options = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(envKeys.list, ["lab", "other"].map(id => ({ id, name: "甲区", class: opts.prod ? "production" : "staging" })));
  client.setQueryData(authKeys.me, { user: { id: opts.actor ?? "owner", subjectType: opts.subject ?? "user" } });
  for (const env of ["lab", "other"]) client.setQueryData(authKeys.navigation(env), { permissions: opts.permissions ?? [read, execute, "deploy.stack:execute"] });
  const posts: unknown[] = [];
  const downloads: string[] = [];
  const queries: string[] = [];
  vi.stubGlobal("fetch", async (input: string, init: RequestInit) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith("/hosts")) return Response.json({ items: [{ id: "id", hostName: "demo", channelType: "agent", goNodeOnline: true },
      { id: "down", hostName: "down", channelType: "agent", goNodeOnline: false }] });
    if (url.pathname.endsWith("/ops/accounts/candidates")) {
      queries.push(url.search);
      if (url.searchParams.has("q") && opts.verify) return opts.verify(init.signal!);
      return Response.json({ items: [{ id: "root", name: "root" }, candidate] });
    }
    if (input === base + "/ops/file-collect" && init.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      return opts.post ? opts.post() : Response.json(run(), { status: 202 });
    }
    if (input === base + "/executions/r") return Response.json(opts.detail ?? run("running"));
    if (input.endsWith("/download") && init.method === "GET") {
      downloads.push(input);
      return opts.download ? opts.download(init.signal!) : new Response(null, { status: 410 });
    }
    throw new Error(input);
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/ops/*", element: <Component /> }],
    { initialEntries: [page + (opts.detail ? "runs/r" : "collect")] });
  render(<ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
    <App><QueryClientProvider client={client}><ConfirmProvider>
      <RouterProvider router={router} />
    </ConfirmProvider></QueryClientProvider></App>
  </ConfigProvider>);
  return { client, posts, downloads, queries, router };
}

const submit = () => screen.getByRole("button", { name: "发起收集" });
const select = () => screen.getByRole("combobox", { name: "执行账号" });
const download = () => screen.queryByRole("button", { name: "下载 demo" });
const textPath = () => screen.getByRole("textbox", { name: "待收集绝对路径" });
const failure = (status: number, details: unknown = {}, code = "VALIDATION_FAILED") =>
  Response.json({ error: { code, message: "请核对", details } }, { status });

async function fill() {
  fireEvent.click(screen.getByText("选择主机"));
  fireEvent.click(await screen.findByRole("checkbox", { name: "选择 demo" }));
  fireEvent.click(screen.getByText("确定"));
  await screen.findByText("更改");
  fireEvent.mouseDown(select());
  fireEvent.click(await screen.findByText("值班 (svc)"));
  fireEvent.change(textPath(), { target: { value: path } });
}

beforeEach(() => {
  vi.stubGlobal("crypto", webcrypto);
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it("未选账号、空主机和无效路径就地阻断，不送请求", async () => {
  const { posts } = mount();
  fireEvent.click(submit());
  await screen.findByText(T.invalid);
  expect(screen.getByText(T.pathError)).toBeTruthy();
  expect(screen.getByText(T.hostError)).toBeTruthy();
  expect(posts).toEqual([]);
});

it("完整生产名确认后传用户名与主机名，202 即使成功仍只看详情回执", async () => {
  const { posts, queries, router } = mount({ prod: true });
  await fill();
  fireEvent.click(submit());
  const modal = within(await screen.findByRole("dialog"));
  const ok = modal.getByRole("button", { name: "发起收集" });
  fireEvent.change(modal.getByRole("textbox"), { target: { value: "甲" } });
  expect(ok.hasAttribute("disabled")).toBe(true);
  expect(posts).toEqual([]);
  fireEvent.change(modal.getByRole("textbox"), { target: { value: "甲区" } });
  fireEvent.click(ok);
  await screen.findByText(T.waiting);
  expect(posts).toEqual([{ executeUser: "svc", hosts: ["demo"], path, confirmEnvironment: "甲区" }]);
  expect(queries.at(-1)).toContain("q=svc");
  expect(router.state.location.pathname).toBe(page + "runs/r");
  expect(download()).toBeNull();
  expect(screen.queryByText(T.verified)).toBeNull();
});

it("非生产不传确认名，能力不足不跳转、不清空、不重复提交", async () => {
  const { posts, router } = mount({ post: () => failure(409, { violations: [{ code: "collection_unavailable" }] }, "GATE_UNSATISFIED") });
  await fill();
  fireEvent.click(submit());
  fireEvent.click(submit());
  await screen.findByText(T.unavailable);
  expect(posts).toEqual([{ executeUser: "svc", hosts: ["demo"], path }]);
  expect(router.state.location.pathname).toBe(page + "collect");
  expect(screen.getByDisplayValue(path)).toBeTruthy();
});

it("服务端多字段拒绝后保留输入，必须改选账号", async () => {
  const { posts } = mount({ post: () => failure(422, { fields: [
    { field: "executeUser", message: "重复登记" }, { field: "hosts", message: "已离线" }, { field: "path", message: "路径失效" },
  ] }) });
  await fill();
  fireEvent.click(submit());
  await screen.findByText("重复登记");
  expect(screen.getByText("已离线")).toBeTruthy();
  expect(screen.getByText("路径失效")).toBeTruthy();
  expect(submit().hasAttribute("disabled")).toBe(true);
  expect(posts).toHaveLength(1);
});

it("账号复核不可用时不提交", async () => {
  const { posts } = mount({ verify: () => Response.json({ items: [{ ...candidate, disabled: true }] }) });
  await fill();
  fireEvent.click(submit());
  await screen.findByText(T.invalid);
  expect(posts).toHaveLength(0);
});

it("切环境后不复用同名账号、路径或迟回的候选复核", async () => {
  let done!: (res: Response) => void;
  const { router, posts } = mount({ verify: () => new Promise<Response>(resolve => { done = resolve; }) });
  await fill();
  fireEvent.click(submit());
  await waitFor(() => expect(done).toBeTruthy());
  await act(async () => { void router.navigate("/console/env/other/ops/collect"); });
  fireEvent.click(await screen.findByText("离开"));
  await waitFor(() => expect(router.state.location.pathname).toContain("/other/"));
  await act(async () => done(Response.json({ items: [candidate] })));
  expect(posts).toEqual([]);
  expect(screen.queryByDisplayValue(path)).toBeNull();
  expect(screen.queryByText("值班 (svc)")).toBeNull();
});

it("响应归属异常时停止重发并提示核对", async () => {
  const { posts } = mount({ post: () => Response.json({ ...run(), envId: "other" }, { status: 202 }) });
  await fill();
  fireEvent.click(submit());
  await screen.findByText(T.unknown);
  expect(submit().hasAttribute("disabled")).toBe(true);
  expect(posts).toHaveLength(1);
});

it.each(["personal_token", "service_account"])("%s 不能发起收集", async subject => {
  const { posts } = mount({ subject });
  await screen.findByText(T.session);
  expect(screen.queryByText("发起收集")).toBeNull();
  expect(posts).toEqual([]);
});

it("只有执行权不能读取候选或提交", async () => {
  const { posts, queries } = mount({ permissions: [execute] });
  expect(select().hasAttribute("disabled")).toBe(true);
  expect(submit().hasAttribute("disabled")).toBe(true);
  expect([queries, posts]).toEqual([[], []]);
});

it("旧控制步骤成功但无逐机文件时不显示成功或下载", async () => {
  const detail = run();
  Object.assign(detail.steps![0], { executorType: "startStep", targets: [] });
  mount({ detail });
  await screen.findByText(T.missing);
  expect(screen.queryByText("成功")).toBeNull();
  expect(download()).toBeNull();
});

it.each(["failed", "unconfirmed", "manual_intervention"])("%s 不开放通用重试、确认成功或下载", async status => {
  mount({ detail: run(status) });
  await screen.findByText(T.receipt);
  expect(screen.queryByText(/重试|确认成功/)).toBeNull();
  expect(download()).toBeNull();
});

it.each([
  { actor: "another" }, { permissions: [read] }, { subject: "personal_token" }, { subject: "service_account" },
])("下载可见性遵守 $actor $permissions $subject 的限制", async opts => {
  mount({ detail: run(), ...opts });
  await screen.findByText(T.verified);
  expect(download()).toBeNull();
});

it("回执过期没有下载动作", async () => {
  mount({ detail: run("succeeded", { ...file, expiresAt: "2020-02-02T00:00:00Z" }) });
  await screen.findByText(T.expired);
  expect(download()).toBeNull();
});

it.each([[410, T.expired], [404, T.unavailableFile], [403, T.denied]] as const)("下载返回 %i 后撤下入口", async (status, label) => {
  const { downloads } = mount({ detail: run(), download: () => failure(status) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await screen.findByText(label);
  expect(downloads).toEqual([file.download]);
  expect(download()).toBeNull();
});

it("相同大小错误摘要的内容不触发保存", async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  mount({ detail: run(), download: () => new Response("xyz", { headers: { "Content-Type": "application/octet-stream" } }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await screen.findByText(T.badFile);
  expect(clicked).not.toHaveBeenCalled();
});

it("在途下载撤权后取消请求且迟回不保存", async () => {
  let finish!: (r: Response) => void;
  let active!: AbortSignal;
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { client } = mount({ detail: run(), download: signal => new Promise<Response>(resolve => { active = signal; finish = resolve; }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  act(() => { client.setQueryData(authKeys.navigation("lab"), { permissions: [read] }); });
  await screen.findByText(T.denied);
  expect(active.aborted).toBe(true);
  await act(async () => finish(new Response("abc", { headers: { "Content-Type": "application/octet-stream" } })));
  expect(clicked).not.toHaveBeenCalled();
});

it("当前环境有通道但离线的已选主机不能进入确认", async () => {
  const { posts } = mount({ prod: true });
  await fill();
  fireEvent.click(screen.getByText("更改"));
  fireEvent.click(await screen.findByRole("checkbox", { name: "选择 down" }));
  fireEvent.click(screen.getByText("确定"));
  fireEvent.click(submit());
  await screen.findByText(T.hostError);
  expect(posts).toHaveLength(0);
});

it("服务端再次核实生产名失败不跳转、不自动重发", async () => {
  const { posts, router } = mount({ prod: true, post: () => failure(422, {}, "production_confirm_required") });
  await fill();
  fireEvent.click(submit());
  const modal = within(await screen.findByRole("dialog"));
  fireEvent.change(modal.getByRole("textbox"), { target: { value: "甲区" } });
  fireEvent.click(modal.getByRole("button", { name: "发起收集" }));
  await screen.findByText(T.confirmAgain);
  expect(posts).toHaveLength(1);
  expect(router.state.location.pathname).toBe(page + "collect");
});

it("提交超时期间不引导用户重新发起", async () => {
  const { posts } = mount({ post: () => failure(504) });
  await fill();
  fireEvent.click(submit());
  await screen.findByText(T.unknown);
  expect(submit().hasAttribute("disabled")).toBe(true);
  expect(posts).toHaveLength(1);
});

it.each([
  { body: "abc", mime: "text/html" }, { body: "ab", mime: "application/octet-stream" },
])("类型或文件大小不符时不保存 $mime", async ({ body, mime }) => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  mount({ detail: run(), download: () => new Response(body, { headers: { "Content-Type": mime } }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await screen.findByText(T.badFile);
  expect(clicked).not.toHaveBeenCalled();
});

it("普通作业仍走原有详情", async () => {
  const detail = run("failed");
  Object.assign(detail.steps![0], { stepKey: "command", executorType: "runScript" });
  mount({ detail });
  await screen.findByText("重试失败项");
  expect(screen.queryByText(T.receipt)).toBeNull();
});

it.each([8 * 1024 ** 2 - 1, 8 * 1024 ** 2, 8 * 1024 ** 2 + 1, 1024 ** 3])(
  "合法回执大小 %i 字节按原目标读取，不带出对象地址或其他字段", size => {
    const data = run("succeeded", { ...file, size, objectUrl: "https://bucket.invalid/forbidden" });
    expect(collectionRows("lab", "r", data)[0].file).toEqual({ size, expiresAt: file.expiresAt, sha256: file.sha256 });
  });

it("无大文件 Worker 时保留合法回执并明确提示，不能发下载请求", async () => {
  vi.stubGlobal("Worker", undefined);
  const { downloads } = mount({ detail: run("succeeded", { ...file, size: 1024 ** 3 }) });
  await screen.findByText(T.unsupported);
  expect(screen.getByText(T.verified)).toBeTruthy();
  expect(download()).toBeNull();
  expect(downloads).toEqual([]);
});

it("收集帮助说明双方协商和旧节点限额", async () => {
  mount();
  await screen.findByText(T.pathHelp);
  expect(T.pathHelp).toMatch(/协商.*1 GiB.*8 MiB/);
});

it("下载过程中取消，响应迟到也不会交付，允许主动重试", async () => {
  let finish!: (r: Response) => void;
  let active!: AbortSignal;
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { downloads } = mount({ detail: run(), download: signal => new Promise<Response>(resolve => { active = signal; finish = resolve; }) });
  const button = await screen.findByRole("button", { name: "下载 demo" });
  fireEvent.click(button); fireEvent.click(button);
  fireEvent.click(await screen.findByRole("button", { name: "取消下载 demo" }));
  expect(active.aborted).toBe(true);
  await act(async () => finish(new Response("abc", { headers: { "Content-Type": "application/octet-stream" } })));
  await screen.findByText(T.cancelled);
  expect(downloads).toHaveLength(1);
  expect(clicked).not.toHaveBeenCalled();
  expect(download()).toBeTruthy();
});

it("页面切环境取消原下载，旧字节不进入新环境", async () => {
  let finish!: (r: Response) => void;
  let active!: AbortSignal;
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { router, downloads } = mount({ detail: run(), download: signal => new Promise<Response>(resolve => { active = signal; finish = resolve; }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await act(async () => { await router.navigate("/console/env/other/ops/runs/r"); });
  expect(active.aborted).toBe(true);
  await act(async () => finish(new Response("abc", { headers: { "Content-Type": "application/octet-stream" } })));
  expect(downloads).toEqual([file.download]);
  expect(download()).toBeNull();
  expect(clicked).not.toHaveBeenCalled();
});

it("下载过程中超过截止时间，正确内容也不会触发保存", async () => {
  let finish!: (r: Response) => void;
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const expiresAt = new Date(Date.now() + 30_000).toISOString();
  mount({ detail: run("succeeded", { ...file, expiresAt }), download: () => new Promise<Response>(resolve => { finish = resolve; }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  vi.spyOn(Date, "now").mockReturnValue(Date.parse(expiresAt));
  await act(async () => finish(new Response("abc", { headers: { "Content-Type": "application/octet-stream" } })));
  await screen.findByText(T.expired);
  expect(clicked).not.toHaveBeenCalled();
});

it.each([true, false])("500 使用安全错误编号及复制入口，不回显原文，优先响应头 %s", async withHeader => {
  const id = "req_1234567890abcdef12345678";
  const headers = new Headers();
  if (withHeader) headers.set("X-Request-Id", id);
  const { downloads } = mount({ detail: run(), download: () => Response.json({
    error: { code: "INTERNAL_ERROR", message: "hidden-detail", details: { requestId: withHeader ? "other-id" : id } },
  }, { status: 500, headers }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await screen.findByText(/12345678/);
  expect(screen.getByRole("button", { name: "复制请求编号" })).toBeTruthy();
  expect(document.body.innerHTML).not.toContain("hidden-detail");
  expect(downloads).toHaveLength(1);
});

it("不能在权限响应指向别的环境时使用同名授权", async () => {
  const { client, downloads } = mount({ detail: run() });
  await screen.findByRole("button", { name: "下载 demo" });
  act(() => { client.setQueryData(authKeys.navigation("lab"), { environmentId: "other", permissions: [read, execute] }); });
  await screen.findByText(T.denied);
  expect(download()).toBeNull();
  expect(downloads).toHaveLength(0);
});

it("摘要核对返回前缓存换成新回执时，旧内容不能交付", async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { client } = mount({ detail: run(), download: () => new Response("abc", { headers: { "Content-Type": "application/octet-stream" } }) });
  let done!: (digest: ArrayBuffer) => void;
  const pending = new Promise<ArrayBuffer>(resolve => { done = resolve; });
  const compute = vi.spyOn(crypto.subtle, "digest").mockReturnValue(pending);
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await waitFor(() => expect(compute).toHaveBeenCalledOnce());
  await act(async () => {
    client.setQueryData(opsKeys.execution("lab", "r"), run("succeeded", { ...file, sha256: "0".repeat(64) }));
    done(Uint8Array.from(file.sha256.match(/../g)!, pair => parseInt(pair, 16)).buffer);
    await pending;
  });
  expect(clicked).not.toHaveBeenCalled();
});

it("完整小文件可核验交付，使用本地 Blob，随后回收地址", async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const create = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:receipt-local");
  const revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  mount({ detail: run(), download: () => new Response("abc", { headers: { "Content-Type": "application/octet-stream" } }) });
  fireEvent.click(await screen.findByRole("button", { name: "下载 demo" }));
  await screen.findByText(T.ready);
  expect(create).toHaveBeenCalledOnce();
  expect(clicked).toHaveBeenCalledOnce();
  expect(clicked.mock.contexts[0]).toMatchObject({ download: "collection.bin", href: "blob:receipt-local" });
  await waitFor(() => expect(revoke).toHaveBeenCalledWith("blob:receipt-local"));
});
