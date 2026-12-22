// /console/components 组件总览回归（DESIGN.md 10.3、P6-02）：
// 1. 核对产品标志四档尺寸 × 三种背景、内嵌字体 ⌘ 示例、无 D24/D29/D51 过期文案与废弃悬浮批量条；
// 2. 核对所有输入与下拉均具可访问名称（0 个无名称 combobox/input）；
// 3. 核对空态默认 32px / 紧凑 24px、无匹配清除、失败重试、Popconfirm 取消聚焦与 5001 台蜂窝按模块聚合切换。
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntApp, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { drawerConfig, modalConfig, theme } from "@/design/theme";
import { ConfirmProvider } from "@/foundation";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { Component as Showcase } from "../showcase/routes";

// jsdom 无原生 Canvas 2D 上下文，真实浏览器已验证 ECharts 渲染；局部替身消除 19 条 not implemented 噪音并保留 TimeSeries 的序列、数值表与空态断言。
vi.mock("@/components/Chart/TimeSeriesImpl", () => ({
  default: ({ ariaLabel, kind, series, x }: { ariaLabel: string; kind: string; series: { name: string; data: (number | null)[] }[]; x: string[] }) => (
    <div
      role="img"
      aria-label={ariaLabel}
      data-chart-kind={kind}
      data-chart-x={x.join(",")}
      data-chart-series={series.map((sr) => `${sr.name}:${sr.data.join("/")}`).join("|")}
    />
  ),
}));

const T = msg.showcase;

function mountShowcase(me?: { isAdmin: boolean }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (me) qc.setQueryData(authKeys.me, { user: { id: "u1", name: "成员", isAdmin: me.isAdmin, subjectType: "user" } });
  const router = createMemoryRouter([{ path: "/console/components", element: <Showcase /> }], {
    initialEntries: ["/console/components"],
  });
  return render(
    <ConfigProvider theme={{ ...theme, token: { ...theme.token, motion: false } }} button={{ autoInsertSpace: false }} modal={modalConfig} drawer={drawerConfig}>
      <AntApp component={false}>
        <QueryClientProvider client={qc}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </AntApp>
    </ConfigProvider>,
  );
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("U-13 组件总览只给平台管理员", () => {
  afterEach(() => vi.unstubAllEnvs());
  it("构建产物里非管理员看到无权访问，管理员照常看到", async () => {
    vi.stubEnv("DEV", false);
    mountShowcase({ isAdmin: false });
    expect(await screen.findByText(msg.shell.states.forbiddenBlockTitle)).toBeTruthy();
    expect(screen.queryByText(T.sqlSample)).toBeNull();
    const plain = document.body.textContent?.length ?? 0;
    cleanup();
    mountShowcase({ isAdmin: true });
    // 管理员看到的是完整的组件总览，远比一个无权访问的提示长
    await waitFor(() => expect(document.body.textContent?.length ?? 0).toBeGreaterThan(plain * 10));
  });
});

describe("/console/components 组件总览（P6-02）", () => {
  it("呈现标志四档尺寸与三种背景、⌘ 字体示例、禁用控件与上传点选，无过期 D24/D29/D51 文案和无名称输入框", () => {
    const { container } = mountShowcase();

    // 标志 3 种背景 × 4 种尺寸 = 12 个
    for (const surface of ["canvas", "card", "dark"]) {
      const box = container.querySelector(`[data-logo-surface="${surface}"]`);
      expect(box, surface).toBeTruthy();
      const svgs = box!.querySelectorAll("svg");
      expect([...svgs].map((el) => el.getAttribute("width"))).toEqual(["16", "24", "32", "48"]);
    }

    // 内嵌字体 ⌘ 示例
    expect(screen.getAllByText(T.fontSampleText).length).toBe(2);

    // 禁用控件、FileUpload 拖放区、PickList 禁用项与一次性凭证
    expect(screen.getByDisplayValue(T.disabledValue)).toHaveProperty("disabled", true);
    expect(screen.getByRole("button", { name: /拖入文件/ })).toBeTruthy();
    expect(screen.getByRole("list", { name: T.pickListSection })).toBeTruthy();
    expect(screen.getByDisplayValue("demo-enroll-example-0001")).toBeTruthy();

    // 零过期文案 & 零废弃悬浮批量条 & 零空锚点 href="#"
    const fullText = container.textContent ?? "";
    for (const stale of ["暂停点", "批准了变更", "申请在 6 台主机", "高危操作", "运行组"]) {
      expect(fullText, stale).not.toContain(stale);
    }
    expect(container.querySelector('[class*="batchDemo"]')).toBeNull();
    expect(container.querySelectorAll('a[href="#"]')).toHaveLength(0);

    // 所有可见非编辑器 input / textarea / select 均有无障碍名称
    const unlabelled: string[] = [];
    for (const el of container.querySelectorAll<HTMLElement>('input:not([type="hidden"]), textarea, select')) {
      if (el.closest(".cm-editor")) continue;
      if (el.getAttribute("type") === "file") continue;
      const id = el.id;
      const hasName =
        Boolean(el.getAttribute("aria-label")) ||
        Boolean(el.getAttribute("aria-labelledby")) ||
        Boolean(el.closest("label")) ||
        Boolean(id && container.querySelector(`label[for="${CSS.escape(id)}"]`));
      if (!hasName) unlabelled.push(`${el.tagName}.${el.className}`);
    }
    expect(unlabelled).toEqual([]);
  });

  it("空态默认主按钮为默认尺寸、紧凑空态为小号按钮，Popconfirm 聚焦取消且 5001 台蜂窝可按模块聚合", async () => {
    mountShowcase();

    // EmptyState 主按钮不用小号（D42）；compact 空态按钮由底座自动收成小号
    const emptyBlock = screen.getByText(T.emptyDesc).closest(".hi-state") as HTMLElement;
    const defaultBtn = within(emptyBlock).getByRole("button", { name: T.newProject });
    expect(defaultBtn.classList.contains("ant-btn-sm")).toBe(false);

    const compactBlock = screen.getByText(T.compactEmptyTitle).closest(".hi-state") as HTMLElement;
    const compactBtn = within(compactBlock).getByRole("button", { name: T.newProject });
    expect(compactBtn.classList.contains("ant-btn-sm")).toBe(true);

    // 无匹配清除与失败重试按钮可触发
    fireEvent.click(screen.getByRole("button", { name: msg.common.clearFilters }));
    fireEvent.click(screen.getByRole("button", { name: msg.common.retry }));

    // Popconfirm 打开后焦点落在“取消”，按 Esc 回焦触发按钮
    const removeBtn = screen.getByRole("button", { name: T.remove });
    removeBtn.focus();
    fireEvent.click(removeBtn);
    const pop = await screen.findByText(T.popTitle);
    const popCard = pop.closest(".ant-popconfirm") as HTMLElement;
    const cancelBtn = within(popCard).getByRole("button", { name: msg.common.cancel });
    await waitFor(() => expect(document.activeElement).toBe(cancelBtn));
    fireEvent.keyDown(cancelBtn, { key: "Escape", keyCode: 27 });
    await waitFor(() => expect(document.activeElement).toBe(removeBtn));

    // 5001 台蜂窝图按模块聚合展开与收起
    const aggBtn = screen.getByRole("button", { name: T.hexAggToggleOn });
    fireEvent.click(aggBtn);
    expect(await screen.findByRole("grid", { name: T.hexAggLabel })).toBeTruthy();
    expect(screen.getByText(/按组汇总 · 12 组/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: T.hexAggToggleOff }));
    expect(screen.queryByRole("grid", { name: T.hexAggLabel })).toBeNull();
  });

  it("图表样例复用 TimeSeries 展示三序列柱图、可切等价数据表核对数值并支持无数据空态反馈", async () => {
    mountShowcase();

    // 默认图表视图：确认 TimeSeries 传入三序列与柱图配置
    const chartImg = await screen.findByRole("img", { name: T.chartTitle });
    expect(chartImg.getAttribute("data-chart-kind")).toBe("bar");
    expect(chartImg.getAttribute("data-chart-x")).toBe("第 1 周,第 2 周,第 3 周,第 4 周");
    expect(chartImg.getAttribute("data-chart-series")).toBe("华东生产:16/22/19/32|华东预发布:10/14/17/12|研发联调:6/8/5/10");

    // 切换至等价数据表视图并核对三环境四周数值
    const tableOpt = screen.getByRole("radio", { name: T.chartViewTable });
    fireEvent.click(tableOpt);
    const table = await screen.findByRole("table", { name: T.chartTitle });
    const headers = [...table.querySelectorAll("thead th")].map((th) => th.textContent?.trim());
    expect(headers).toEqual([msg.common.time, ...T.chartEnvs]);
    const bodyRows = [...table.querySelectorAll("tbody tr")].map((tr) =>
      [...tr.querySelectorAll("td")].map((td) => td.textContent?.trim()),
    );
    expect(bodyRows).toEqual([
      ["第 1 周", "16", "10", "6"],
      ["第 2 周", "22", "14", "8"],
      ["第 3 周", "19", "17", "5"],
      ["第 4 周", "32", "12", "10"],
    ]);

    // 切换无数据示例：显示空态，不展示数据表或空坐标轴
    const emptyBtn = screen.getByRole("button", { name: T.chartEmptyToggle });
    fireEvent.click(emptyBtn);
    expect(screen.getByText(msg.common.chartEmpty)).toBeTruthy();
    expect(screen.queryByRole("table", { name: T.chartTitle })).toBeNull();
    expect(emptyBtn.getAttribute("aria-pressed")).toBe("true");

    // 恢复数据并切回图表视图
    fireEvent.click(screen.getByRole("button", { name: T.chartEmptyRestore }));
    expect(screen.queryByText(msg.common.chartEmpty)).toBeNull();
    expect(screen.getByRole("table", { name: T.chartTitle })).toBeTruthy();
    fireEvent.click(screen.getByRole("radio", { name: T.chartViewChart }));
    expect(screen.queryByRole("table", { name: T.chartTitle })).toBeNull();
  });

  it("蜂窝原位刷新示例支持删除留空、新增排到组尾、显式重排与模拟重进清空", () => {
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(320);
    mountShowcase();

    const refreshGrid = screen.getByRole("grid", { name: T.hexRefreshLabel });
    const pathD = (id: string) => refreshGrid.querySelector(`#hex-${id} path`)!.getAttribute("d");
    const slot0D = pathD("rf-1");
    const slot1D = pathD("rf-2");

    // 删除首台：rf-2 路径坐标不变，格数 6 -> 5
    fireEvent.click(screen.getByRole("button", { name: T.hexRefreshDeleteFirst }));
    expect(within(refreshGrid).getAllByRole("gridcell")).toHaveLength(5);
    expect(pathD("rf-2")).toBe(slot1D);

    // 新增主机：排到组尾，不回填 rf-1 的槽位 0
    fireEvent.click(screen.getByRole("button", { name: T.hexRefreshAddTail }));
    expect(within(refreshGrid).getAllByRole("gridcell")).toHaveLength(6);
    expect(pathD("rf-2")).toBe(slot1D);
    expect(pathD("rf-7")).not.toBe(slot0D);

    // 显式重排：清空空位，新输入首位 rf-7 落入槽位 0
    fireEvent.click(screen.getByRole("button", { name: T.hexRefreshRelayout }));
    expect(pathD("rf-7")).toBe(slot0D);

    // 再次删除首台后模拟重进页面（卸载重挂）：不残留旧空位
    fireEvent.click(screen.getByRole("button", { name: T.hexRefreshDeleteFirst }));
    expect(pathD("rf-2")).toBe(slot1D);
    fireEvent.click(screen.getByRole("button", { name: T.hexRefreshRemount }));
    const remountedGrid = screen.getByRole("grid", { name: T.hexRefreshLabel });
    expect(remountedGrid.querySelector("#hex-rf-2 path")!.getAttribute("d")).toBe(slot0D);
  });

  it("演示按钮与告警动作点击提供本地无副作用反馈，手机分栏导航可本地切分区", async () => {
    mountShowcase();

    // “查看节点”为可点击链接按钮（非死链 href="#"），点击出现本地演示提示
    fireEvent.click(screen.getByRole("button", { name: T.viewNodes }));
    expect(await screen.findByText(T.actionDemo(T.viewNodes))).toBeTruthy();

    // 按钮示例中的“保存”与“刷新”点击均有本地反馈
    fireEvent.click(screen.getAllByRole("button", { name: msg.common.save })[0]!);
    expect(await screen.findByText(T.actionDemo(msg.common.save))).toBeTruthy();
    fireEvent.click(screen.getAllByRole("button", { name: msg.common.refresh })[0]!);
    expect(await screen.findByText(T.actionDemo(msg.common.refresh))).toBeTruthy();

    // 手机分栏分区导航可本地切换到“成员”
    fireEvent.click(screen.getByRole("link", { name: "成员" }));
    expect(await screen.findByText(`${T.phoneMain}${msg.common.titleSep}成员`)).toBeTruthy();
  });
});
