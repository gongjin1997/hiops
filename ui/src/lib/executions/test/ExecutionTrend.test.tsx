import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { authKeys } from "@/lib/auth";
import { HomePage } from "@/features/home/pages/HomePage";
import { MetricsPage } from "@/features/monitor/pages/MetricsPage";
import type { OverviewDay } from "../overview";

const days = Array.from({ length: 14 }, (_, i) => ({
  day: i < 9 ? "2024-02-" + (21 + i) : "2024-03-0" + (i - 8),
  total: i === 6 || i === 7 ? 2 : i === 13 ? 1 : 0,
  failed: i === 6 ? 2 : i === 7 ? 1 : 0,
  done: i === 7 || i === 13 ? 1 : 0,
}));
const list = "/console/env/lab/ops/runs";
const failed = list + "?from=2024-02-28&to=2024-03-05&status=failed";
const tile = "近 7 天失败作业";

function Location() {
  const location = useLocation();
  return <output>{location.pathname + location.search}</output>;
}

function mount(page: string, data: OverviewDay[], allow = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const permissions = ["observe.metric:read", ...(allow ? ["ops.record:read"] : [])];
  client.setQueryData(authKeys.navigation("lab"), { permissions });
  vi.stubGlobal("fetch", vi.fn(async (url: string) =>
    Response.json(url.includes("/overview") ? { days: data, total: 500, active: 99 } : { items: [] })));
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/console/env/lab/" + page + "?status=failed"]}>
        <Routes>
          <Route path="/console/env/:env/home" element={<HomePage />} />
          <Route path="/console/env/:env/monitor/metrics" element={<MetricsPage />} />
          <Route path={list} element={<Location />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  // jsdom 核对表格及卡片，SVG 的渲染、命中和焦点在四档真实浏览器视口中验证。
  if (page === "monitor/metrics") fireEvent.click(screen.getByText("数据表"));
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe.each(["home", "monitor/metrics"])("%s 按总览 UTC 日期下钻", (page) => {
  it("跨闰日取最后七天，键盘打开同环境失败明细", async () => {
    mount(page, days);
    await waitFor(() => expect(screen.getByText(tile).closest("a")?.getAttribute("href")).toBe(failed));
    const link = screen.getByText(tile).closest("a")!;
    expect(link.textContent).toContain("较前 7 天减少 1 次");
    link.focus();
    await userEvent.keyboard("{Enter}");
    expect(screen.getByText(failed)).toBeTruthy();
  });
  it("完整的零值与缺失的失败字段各自处理", async () => {
    mount(page, days.map((d) => ({ ...d, total: 0, failed: 0, done: 0 })));
    await screen.findByText("与前 7 天持平");
    expect(screen.getByText(tile).closest("a")?.getAttribute("href")).toBe(failed);
    expect(document.querySelectorAll('a[href*="from="]')).toHaveLength(1);
    cleanup();
    mount(page, days.map((d) => ({ ...d, total: 0, failed: undefined, done: 0 })));
    await screen.findByText("近 14 天暂无部署记录");
    expect(screen.getByText(tile).parentElement?.textContent).toContain("—");
    expect(screen.getByText(tile).closest("a")).toBeNull();
    expect(screen.queryByText("与前 7 天持平")).toBeNull();
  });
  it("不足七日或无执行记录权限不创建失败链接", async () => {
    mount(page, days.slice(-3));
    await waitFor(() => expect(screen.getByText(tile).closest("a")).toBeNull());
    cleanup();
    mount(page, days, false);
    await screen.findByText("较前 7 天减少 1 次");
    expect(document.querySelector('a[href*="/ops/runs"]')).toBeNull();
  });
});

it("首页非空日期各有入口，空格打开成功当天且不继承失败筛选", async () => {
  mount("home", days);
  await screen.findByText("共 5 次，成功 2 次");
  const links = document.querySelectorAll<HTMLAnchorElement>('a[href*="from="]:not([href*="status="])');
  expect(links).toHaveLength(3);
  links[2].focus();
  await userEvent.keyboard(" ");
  expect(screen.getByText(list + "?from=2024-03-05&to=2024-03-05")).toBeTruthy();
});

it.each(["home", "monitor/metrics"])("%s 日期断档不合成完整的 7 天", async (page) => {
  mount(page, days.filter((_, i) => i !== 9));
  await waitFor(() => expect(screen.getByText(tile).parentElement?.textContent).toContain("—"));
  expect(screen.getByText(tile).closest("a")).toBeNull();
  expect(screen.queryByText("与前 7 天持平")).toBeNull();
});

it.each(["home", "monitor/metrics"])("%s 只缺前周失败数仍能进入最近七天，隐藏对比", async (page) => {
  mount(page, days.map((d, i) => i ? d : { ...d, failed: undefined }));
  await waitFor(() => expect(screen.getByText(tile).closest("a")?.getAttribute("href")).toBe(failed));
  expect(screen.queryByText(/前 7 天/)).toBeNull();
});
