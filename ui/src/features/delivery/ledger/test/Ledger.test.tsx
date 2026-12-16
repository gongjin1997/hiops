import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { MemoryRouter } from "react-router";
import { authKeys } from "@/lib/auth";
import type { AcceptanceReport } from "../../api";
import { Ledger } from "../Ledger";
import { checkedPage, checkedReport } from "../model";
import M from "../messages.json";

const platform = "system.environment:read";
const read = "delivery.project:read";
const all = "/api/v1/system/delivery/ledger";
const ledger = (id: string) => "/api/v1/environments/" + id + "/delivery/ledger";
const row = (name: string, envId = "main") => ({
  envId, projectName: name, projectId: "demo", id: "report", scenario: "deploy", product: "suite", version: "1.0",
  status: "accepted", reportDigest: "digest",
});
const page = (name: string, env?: string, nextCursor?: string) => Response.json({ items: [row(name, env)], nextCursor });
const navigation = (environmentId: string, admin = true) => ({
  environmentId, permissions: [read, platform], platformPermissions: admin ? [platform] : [],
});
const actor = (id: string, admin = true) => ({ user: { subjectType: "user", id }, platformPermissions: admin ? [platform] : [] });
const calls: URL[] = [];
const deferred = () => {
  let resolve!: (r: Response) => void;
  const promise = new Promise<Response>(r => { resolve = r; });
  return { promise, resolve };
};

function mount(reply: (url: URL) => Promise<Response> | Response, admin = true) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(authKeys.me, actor("alice"));
  for (const env of ["main", "lab"]) client.setQueryData(authKeys.navigation(env), navigation(env, admin));
  vi.stubGlobal("fetch", vi.fn((path: string, init?: RequestInit) => {
    expect(init?.method || "GET").toBe("GET");
    const url = new URL(path, "http://localhost");
    calls.push(url);
    return Promise.resolve(reply(url));
  }));
  const tree = (env: string) => <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
    <App><QueryClientProvider client={client}><MemoryRouter><Ledger env={env} /></MemoryRouter></QueryClientProvider></App>
  </ConfigProvider>;
  const view = render(tree("main"));
  return { client, switchEnv: () => view.rerender(tree("lab")) };
}

beforeEach(() => {
  calls.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it("环境中同名权限不能替代平台权限", async () => {
  mount(() => page("本地"), false);
  await screen.findByText("本地");
  expect(screen.queryByText("全部环境")).toBeNull();
  expect(calls.map(u => u.pathname)).toEqual([ledger("main")]);
});

it.each(["user", "platform", "nav", "env"])("平台请求未完成时切换 %s 丢弃旧范围及回执", async kind => {
  const late = deferred();
  let n = 0;
  const { client, switchEnv } = mount(u => u.pathname === all ? late.promise :
    page("本地" + ++n, u.pathname === ledger("lab") ? "lab" : "main"));
  await screen.findByText("本地1");
  fireEvent.click(screen.getByText("全部环境"));
  await waitFor(() => expect(calls.at(-1)?.pathname).toBe(all));
  act(() => {
    if (kind === "env") switchEnv();
    else if (kind === "nav") client.setQueryData(authKeys.navigation("main"), navigation("main", false));
    else client.setQueryData(authKeys.me, actor(kind === "user" ? "bob" : "alice", kind !== "platform"));
  });
  await screen.findByText("本地2");
  await act(async () => { late.resolve(page("迟到的跨环境记录", "lab")); await late.promise; });
  expect(screen.queryByText("迟到的跨环境记录")).toBeNull();
  if (kind === "platform" || kind === "nav") expect(screen.queryByText("全部环境")).toBeNull();
  expect(calls.filter(u => u.pathname === all)).toHaveLength(1);
});

it("撤权隐藏已经展示的报告，恢复权限不自动重开", async () => {
  const { client } = mount(u => u.pathname === all ? page("外部", "lab") :
    u.pathname.endsWith("/acceptance-report") ? Response.json({ ...row("外部", "lab"), acceptedBy: "审核样本" }) : page("本地"));
  await screen.findByText("本地");
  fireEvent.click(screen.getByText("全部环境"));
  fireEvent.click(await screen.findByText("外部"));
  await screen.findByText("审核样本");
  expect(calls.at(-1)?.pathname).toBe("/api/v1/environments/lab/delivery/projects/demo/acceptance-report");
  act(() => { client.setQueryData(authKeys.navigation("main"), navigation("main", false)); });
  await screen.findByText("本地");
  expect(screen.queryByText("审核样本")).toBeNull();
  expect(screen.queryByText("外部")).toBeNull();
  act(() => { client.setQueryData(authKeys.navigation("main"), navigation("main")); });
  await screen.findByText("全部环境");
  expect(screen.queryByText("审核样本")).toBeNull();
  expect(calls.filter(u => u.pathname === all)).toHaveLength(1);
});

it("下一页迟回不能替换新搜索的结果，原游标不进入新检索", async () => {
  const late = deferred();
  mount(u => u.searchParams.has("cursor") ? late.promise :
    u.searchParams.has("q") ? page("命中") : page("首页记录", "main", "next+/="));
  await screen.findByText("首页记录");
  fireEvent.click(screen.getByText("下一页"));
  await waitFor(() => expect(calls.at(-1)?.searchParams.get("cursor")).toBe("next+/="));
  const input = screen.getByLabelText(M.search);
  fireEvent.change(input, { target: { value: " 关键词_% " } });
  fireEvent.keyDown(input, { key: "Enter", keyCode: 13 });
  await screen.findByText("命中");
  await act(async () => { late.resolve(page("旧页")); await late.promise; });
  expect(screen.queryByText("旧页")).toBeNull();
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ q: "关键词_%", limit: "20" });
});

it.each([{ id: "other" }, { envId: "lab" }, { projectId: "another" }, { reportDigest: "bad" }])("拒绝错属报告 %#", fields => {
  const entry = row("来源");
  expect(() => checkedReport(entry, { ...entry, ...fields } as unknown as AcceptanceReport)).toThrow(M.reportFailed);
});
it.each(["..", ".", "a/b", "a?b", ""])("无效目标 %#", projectId => {
  expect(() => checkedPage({ items: [{ ...row("来源"), projectId }] }, "main", true, [])).toThrow();
});
it("拒绝游标回环、重复和跨环境行", () => {
  const entry = row("来源");
  expect(() => checkedPage({ items: [entry], nextCursor: "old" }, "main", false, ["old"])).toThrow(M.invalidCursor);
  expect(() => checkedPage({ items: [entry, entry] }, "main", false, [])).toThrow();
  expect(() => checkedPage({ items: [entry] }, "lab", false, [])).toThrow();
});
