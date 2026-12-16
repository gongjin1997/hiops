import { useState } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ConfigProvider } from "antd";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { setUnauthenticatedHandler } from "@/lib/request/client";
import { KitFiles, type KitSelection } from "../../sections/StepCandidates";
import M from "../../stepMessages.json";
import L from "@/components/VersionChoice/messages.json";

const env = "环境 +1";
const prefix = "/api/v1/environments/" + encodeURIComponent(env) + "/product-versions/";
const access = "delivery.project:read";
const first = { id: "v-221", product: "sample", version: "release-221", name: "" };
const last = { id: "v-001", product: "sample", version: "Build.Tail", name: "End %_Note" };
const file = { relPath: "db/upgrade.sql", id: "db/upgrade.sql", sha256: "a".repeat(64), sizeBytes: 0 };
const title = "sample · Build.Tail · End %_Note";
const cursor = "opaque+/=_1";
const page = (item = first, nextCursor?: string) => Response.json({ items: [item], nextCursor });
const deny = (status: number, field?: string) =>
  Response.json({ error: { message: "private-error", details: { field } } }, { status });
const box = () => screen.getByRole("combobox", { name: M.kitVersion });
const open = () => fireEvent.mouseDown(box());
const search = (value: string) => fireEvent.change(box(), { target: { value } });
const click = async (name: string) => fireEvent.click(await screen.findByRole("button", { name }));
const next = () => click(msg.common.nextPage);
const calls: { url: URL; init: RequestInit }[] = [];
const queries = () => calls.filter(c => c.url.pathname === prefix + "candidates")
  .map(c => Object.fromEntries(c.url.searchParams));

function mount(reply: (params: URLSearchParams) => Response | Promise<Response>, grants = [access], environmentId = env) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  const permissions = (list: string[]) => client.setQueryData(authKeys.navigation(env), { permissions: list, environmentId });
  client.setQueryData(authKeys.me, { user: { id: "u" } });
  permissions(grants);
  vi.stubGlobal("fetch", async (input: string, init: RequestInit) => {
    const url = new URL(input, "http://local");
    calls.push({ url, init });
    if (url.pathname === prefix + "candidates") return reply(url.searchParams);
    return Response.json({ items: [file] });
  });
  function Form() {
    const [choice, select] = useState<KitSelection>();
    return <>
      <KitFiles env={env} selected={choice} select={select} />
      <output>{choice?.version}</output>
    </>;
  }
  render(<QueryClientProvider client={client}>
    <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}><Form /></ConfigProvider>
  </QueryClientProvider>);
  return { client, permissions };
}

beforeEach(() => {
  calls.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => {
  cleanup();
  setUnauthenticatedHandler(null);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  for (const { url, init } of calls) {
    expect(init.method).toBe("GET");
    expect([prefix + "candidates", prefix + "v-001/files", prefix + "v-221/files"]).toContain(url.pathname);
  }
});

it("按环境检索与翻页，原样续传游标，选末项只读取该版文件", async () => {
  mount(p => p.has("cursor") ? page(last) : page(first, cursor));
  expect(calls).toHaveLength(0);
  open();
  await screen.findByTitle("sample · release-221");
  search("  End %_Note  ");
  await waitFor(() => expect(queries()).toHaveLength(2));
  await next();
  await screen.findByTitle(title);
  expect(queries()).toEqual([{ limit: "20" }, { q: last.name, limit: "20" }, { q: last.name, limit: "20", cursor }]);
  expect(screen.getByRole<HTMLButtonElement>("button", { name: msg.common.nextPage }).disabled).toBe(true);
  await click(msg.common.prevPage);
  await screen.findByTitle("sample · release-221");
  expect(queries().at(-1)).toEqual({ q: last.name, limit: "20" });
  await next();
  fireEvent.click(await screen.findByTitle(title));
  await screen.findByText(file.relPath);
  expect(calls.at(-1)?.url.pathname).toBe(prefix + "v-001/files");
  await click(M.select);
  expect(screen.getByText(last.id, { selector: "output" })).toBeTruthy();
  open();
  fireEvent.click(await screen.findByTitle("sample · release-221"));
  await screen.findByText(file.relPath);
  expect(screen.queryByText(last.id, { selector: "output" })).toBeNull();
  expect(calls.at(-1)?.url.pathname).toBe(prefix + "v-221/files");
});

it("清空查询回到首屏，空列表与未命中不同", async () => {
  mount(() => Response.json({ items: [] }));
  open();
  await screen.findByText(L.empty);
  search("absent");
  await screen.findByText(L.noMatch);
  search("");
  await screen.findByText(L.empty);
  expect(queries()).toEqual([{ limit: "20" }, { limit: "20", q: "absent" }, { limit: "20" }]);
});

it("已过期游标不再尝试，可从首屏重查", async () => {
  mount(p => p.has("cursor") ? deny(400, "cursor") : page(first, cursor));
  open();
  await next();
  await screen.findByText(L.cursor);
  expect(screen.queryByTitle("sample · release-221")).toBeNull();
  await click(L.restart);
  await screen.findByTitle("sample · release-221");
  expect(queries()).toEqual([{ limit: "20" }, { limit: "20", cursor }, { limit: "20" }]);
});

it("重复游标不可继续或点选异常页", async () => {
  mount(() => page(first, cursor));
  open();
  await next();
  await screen.findByText(L.cursor);
  expect(screen.queryByTitle("sample · release-221")).toBeNull();
  expect(queries()).toHaveLength(2);
});

it.each([401, 403, 404, 500])("状态 %i 不回显服务器信息，不自动重试", async status => {
  mount(() => deny(status));
  open();
  await screen.findByText(status === 500 ? L.failed : L.denied);
  expect(document.body.textContent).not.toContain("private-error");
  expect(calls).toHaveLength(1);
});

it.each([
  { items: [first, first] }, { items: [{ ...first, id: ".." }] }, { items: [{ ...first, envId: "other" }] },
  { items: [null] }, { items: [first], nextCursor: 2 }, { items: [], nextCursor: cursor },
  { items: [{ ...first, name: null }] }, { items: [{ ...first, path: "private-path" }] },
])("候选回执异常时禁止选取 %#", async data => {
  mount(() => Response.json(data));
  open();
  await screen.findByText(L.failed);
  expect(document.body.textContent).not.toContain("private-path");
  expect(calls).toHaveLength(1);
});

it.each([false, true])("无权或导航错属时不请求版本 %s", async wrong => {
  mount(() => page(), wrong ? [access] : [], wrong ? "another" : env);
  await screen.findByText(M.noAccess);
  expect(calls).toHaveLength(0);
});

it("撤权立即丢弃已选和游标，恢复后重新选择", async () => {
  const { permissions } = mount(() => page(last));
  open();
  fireEvent.click(await screen.findByTitle(title));
  await click(M.select);
  await screen.findByText(last.id, { selector: "output" });
  act(() => { permissions([]); });
  await screen.findByText(M.noAccess);
  expect(screen.queryByText(last.id, { selector: "output" })).toBeNull();
  act(() => { permissions([access]); });
  await screen.findByLabelText(M.kitVersion);
  expect(screen.queryByText(file.relPath)).toBeNull();
  expect(calls).toHaveLength(2);
});

it("旧搜索迟回 401 忽略，当前拒绝仍交给外壳", async () => {
  const login = vi.fn();
  setUnauthenticatedHandler(login);
  let finish!: (value: Response) => void;
  const slow = new Promise<Response>(resolve => { finish = resolve; });
  mount(p => !p.has("q") ? slow : p.get("q") === "end" ? page(last) : deny(401));
  open();
  await waitFor(() => expect(calls).toHaveLength(1));
  search("end");
  await screen.findByTitle(title);
  expect(calls[0].init.signal?.aborted).toBe(true);
  await act(async () => { finish(deny(401)); await slow; });
  expect(screen.getByTitle(title)).toBeTruthy();
  expect(login).not.toHaveBeenCalled();
  search("again");
  await screen.findByText(L.denied);
  expect(login).toHaveBeenCalledTimes(1);
});
