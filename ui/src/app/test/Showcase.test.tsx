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
import { Component as Showcase } from "../showcase/routes";

const T = msg.showcase;

function mountShowcase() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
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

    // 零过期文案 & 零废弃悬浮批量条
    const fullText = container.textContent ?? "";
    for (const stale of ["暂停点", "批准了变更", "申请在 6 台主机", "高危操作", "运行组"]) {
      expect(fullText, stale).not.toContain(stale);
    }
    expect(container.querySelector('[class*="batchDemo"]')).toBeNull();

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

    // 默认图表视图：切换至等价数据表视图并核对三环境四周数值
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
});
