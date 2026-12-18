import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Col, ConfigProvider, Form, Row } from "antd";
import { authKeys } from "@/lib/auth";
import { EnvironmentCandidate } from "../EnvironmentCandidate";
import { useCandidateCheck } from "../api";

const target = { id: "east", name: "东部集群", description: "受保护目标", disabled: false };
const archived = { id: "app-1", name: "旧版服务", disabled: true, disabledReason: "应用已归档，不可选择" };
const calls: URL[] = [];
const response = (items: object[], nextCursor?: string) => Response.json({ items, nextCursor });
const failed = (status: number) => Response.json({ error: { message: "查询失败" } }, { status });

function delayedResponse() {
  let resolve!: (value: Response) => void;
  const promise = new Promise<Response>(done => { resolve = done; });
  return { promise, resolve };
}

function stub(handler: (url: URL, signal: AbortSignal) => Response | Promise<Response>) {
  vi.stubGlobal("fetch", vi.fn((path: string, init: RequestInit) => {
    const url = new URL(path, "http://localhost");
    calls.push(url);
    return handler(url, init.signal!);
  }));
}

function mount(field: "application" | "environment" = "environment", allowed = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = (env: string) => {
    client.setQueryData(authKeys.navigation(env), { permissions: allowed ? ["env.settings:read"] : [] });
    return (
      <ConfigProvider theme={{ token: { motion: false } }}>
        <QueryClientProvider client={client}>
          <Form><EnvironmentCandidate env={env} field={field} /></Form>
        </QueryClientProvider>
      </ConfigProvider>
    );
  };
  const { rerender } = render(view("east/1"));
  return (env: string) => rerender(view(env));
}

const combo = () => screen.getByRole("combobox");
const open = () => fireEvent.mouseDown(combo());
const search = (value: string) => fireEvent.change(combo(), { target: { value } });

beforeEach(() => {
  calls.length = 0;
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("归档项有禁用原因，不能点击选中", async () => {
  stub(() => response([archived]));
  mount("application");
  open();
  await screen.findByText(archived.disabledReason);
  expect(calls[0].pathname).toBe("/api/v1/environments/east%2F1/applications");
  fireEvent.click(screen.getByText(archived.name));
  expect(combo().getAttribute("aria-expanded")).toBe("true");
  expect(screen.getByText("选择应用")).toBeTruthy();
});

it("首屏和更多分开加载，重复点击只翻一页，去重并识别缺失的末页游标", async () => {
  const first = delayedResponse();
  const second = delayedResponse();
  stub(url => {
    if (url.searchParams.has("q")) return response([]);
    if (url.searchParams.has("cursor")) return second.promise;
    return calls.length === 1 ? first.promise : response([]);
  });
  mount();
  open();
  await screen.findByText("正在读取…");
  first.resolve(response([{ ...target, id: "old" }], "next+1"));
  const more = await screen.findByText("加载更多");
  fireEvent.click(more);
  fireEvent.click(more);
  await screen.findByText("正在加载更多…");
  expect(calls.map(url => Object.fromEntries(url.searchParams))).toEqual([{ limit: "20" }, { limit: "20", cursor: "next+1" }]);
  second.resolve(response([{ ...target, id: "old", name: "旧集群" }, target]));
  await screen.findByText("已显示全部 2 项");
  expect(screen.queryByText("加载更多")).toBeNull();
  fireEvent.click(screen.getByText(target.name));
  open();
  search("不存在");
  await waitFor(() => expect(calls.at(-1)?.searchParams.get("q")).toBe("不存在"));
  expect(calls.at(-1)?.searchParams.has("cursor")).toBe(false);
  await screen.findByText("未找到匹配的选项");
  fireEvent.keyDown(combo(), { key: "Escape", keyCode: 27 });
  expect(screen.getByText(target.name)).toBeTruthy();
});

it("切换搜索和环境取消旧请求，忽略迟到响应且不继承游标", async () => {
  const delayed = delayedResponse();
  const more = delayedResponse();
  const signals: AbortSignal[] = [];
  stub((url, signal) => {
    signals.push(signal);
    if (url.searchParams.has("cursor")) return more.promise;
    if (url.searchParams.get("q") === "旧") return delayed.promise;
    if (url.searchParams.get("q") === "新") return response([target], "c");
    return response([], "");
  });
  const change = mount();
  open();
  await screen.findByText("暂无选项");
  search("旧");
  await waitFor(() => expect(calls).toHaveLength(2));
  search("新");
  await screen.findByText(target.name);
  expect(signals[1].aborted).toBe(true);
  await act(async () => delayed.resolve(response([archived])));
  expect(screen.queryByText(archived.name)).toBeNull();
  fireEvent.click(screen.getByText("加载更多"));
  await screen.findByText("正在加载更多…");
  change("west");
  open();
  await screen.findByText("暂无选项");
  expect(signals[3].aborted).toBe(true);
  await act(async () => more.resolve(response([archived])));
  expect(screen.queryByText(archived.name)).toBeNull();
  expect(calls.at(-1)?.pathname).toBe("/api/v1/environments/west/deployment-targets");
  expect(Object.fromEntries(calls.at(-1)!.searchParams)).toEqual({ limit: "20" });
});

it("搜索无结果区别于无数据，首次和后续失败都可重试", async () => {
  const results = [failed(500), response([], ""), response([], ""), response([target], "p2"), failed(500), response([], "")];
  stub(() => results.shift()!);
  mount();
  open();
  fireEvent.click(await screen.findByText("重试"));
  await screen.findByText("暂无选项");
  search("未登记");
  await screen.findByText("未找到匹配的选项");
  search("");
  fireEvent.click(await screen.findByText("加载更多"));
  const retry = await screen.findByText("重试");
  expect(screen.getByText(target.name)).toBeTruthy();
  fireEvent.click(retry);
  await screen.findByText("已显示全部 1 项");
  expect(calls.slice(-2).map(url => url.searchParams.get("cursor"))).toEqual(["p2", "p2"]);
});

it.each([false, true])("本地权限和接口拒绝均有明确原因，具备本地权限 %s", async (allowed) => {
  stub(() => failed(403));
  mount("environment", allowed);
  open();
  await screen.findByText(/没有读取环境设置的权限/);
  expect(calls).toHaveLength(allowed ? 1 : 0);
  expect(screen.queryByText("重试")).toBeNull();
});

it("权限被移除后接口可能隐藏环境，不能再选择前页内容", async () => {
  stub(url => url.searchParams.has("cursor") ? failed(404) : response([target], "next"));
  mount();
  open();
  fireEvent.click(await screen.findByText("加载更多"));
  await screen.findByText("此环境已不可访问");
  expect(screen.queryByText(target.name)).toBeNull();
  expect(screen.queryByText("重试")).toBeNull();
});

it("写入前按原标识精确核验，允许匹配落在次页，拒绝跨环境、删除和改名", async () => {
  const picked = { ...target, env: "lab" };
  const { result } = renderHook(() => useCandidateCheck("lab", true));
  stub(url => url.searchParams.has("cursor") ? response([target]) : response([{ ...target, id: "east-2" }], "next"));
  await result.current(picked);
  expect(calls.map(url => url.searchParams.get("q"))).toEqual(["east", "east"]);
  await expect(result.current({ ...picked, env: "other" })).rejects.toThrow("已失效");
  stub(() => response([]));
  await expect(result.current(picked)).rejects.toThrow("已失效");
  stub(() => response([{ ...target, name: "已更名" }]));
  await expect(result.current(picked)).rejects.toThrow("已失效");
});

it("提交复查中切换环境，即使响应迟到也不放行", async () => {
  const wait = delayedResponse();
  stub(() => wait.promise);
  const { result, rerender } = renderHook(env => useCandidateCheck(env, true), { initialProps: "lab" });
  const pending = result.current({ ...target, env: "lab" });
  rerender("other");
  wait.resolve(response([target]));
  await expect(pending).rejects.toThrow("表单已失效");
});

it("DEF-FE-01：两列并排时自适应列宽不写死 480px，已选应用后部署目标仍可点击与键盘选择", async () => {
  const appItem = { id: "orders", name: "订单服务", disabled: false };
  stub(url => {
    if (url.pathname.endsWith("/applications")) return response([appItem]);
    return response([target]);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(authKeys.navigation("lab"), { permissions: ["env.settings:read"] });
  let latest: Record<string, unknown> = {};
  const { container } = render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <QueryClientProvider client={client}>
        <Form layout="vertical" onValuesChange={(_, all) => { latest = all; }}>
          <Row gutter={[24, 16]}>
            <Col xs={24} lg={12}><EnvironmentCandidate env="lab" field="application" /></Col>
            <Col xs={24} lg={12}><EnvironmentCandidate env="lab" field="environment" /></Col>
          </Row>
        </Form>
      </QueryClientProvider>
    </ConfigProvider>,
  );

  const selects = container.querySelectorAll<HTMLElement>(".ant-select");
  expect(selects).toHaveLength(2);
  for (const el of selects) {
    expect(el.style.width).toBe("100%");
    expect(el.style.maxWidth).toBe("100%");
  }

  // 先选应用（触发清除按钮出现），再直接操作部署目标
  const appBox = screen.getByRole("combobox", { name: /应用/ });
  const envBox = screen.getByRole("combobox", { name: /部署目标/ });
  fireEvent.mouseDown(appBox);
  fireEvent.click((await screen.findAllByText(appItem.name)).at(-1)!);
  await waitFor(() => expect(latest.application).toEqual({ env: "lab", id: "orders", name: "订单服务" }));
  expect(screen.getByRole("button", { name: "Clear" })).toBeTruthy();

  // 键盘选择部署目标
  fireEvent.mouseDown(envBox);
  await screen.findByText(target.name);
  fireEvent.keyDown(envBox, { key: "ArrowDown", keyCode: 40 });
  fireEvent.keyDown(envBox, { key: "Enter", keyCode: 13 });
  await waitFor(() => expect(latest.environment).toEqual({ env: "lab", id: "east", name: "东部集群" }));
});
