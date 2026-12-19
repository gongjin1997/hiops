// 主题与视觉规则回归（DESIGN.md 4.3、4.8、5.1、5.2、5.6、5.11、5.14）：
// 1. 大号按钮与输入类控件圆角固定为 8px（不随卡片的 borderRadiusLG 变成 12px）；
// 2. drawerConfig 把抽屉关闭按钮放在头部最右（DOM 顺序也在标题之后），App.tsx 全局挂载；
// 3. overrides.css 锁定 40px 表头、状态点 8px 形状与动效降级；sideToggle 焦点环用陶土色。
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { ConfigProvider } from "antd";
import { FormDrawer } from "@/foundation";
import { drawerConfig, theme } from "../theme";

afterEach(cleanup);

describe("主题令牌、抽屉关闭位置与全局样式覆盖", () => {
  it("大号按钮与输入类控件 borderRadiusLG 为 8px，卡片级全局 borderRadiusLG 仍为 12px", () => {
    expect(theme.token?.borderRadius).toBe(8);
    expect(theme.token?.borderRadiusLG).toBe(12);
    expect(theme.components?.Button?.borderRadiusLG).toBe(8);
    expect(theme.components?.Input?.borderRadiusLG).toBe(8);
    expect(theme.components?.InputNumber?.borderRadiusLG).toBe(8);
    expect(theme.components?.Select?.borderRadiusLG).toBe(8);
    expect(theme.components?.DatePicker?.borderRadiusLG).toBe(8);
  });

  it("drawerConfig 把抽屉关闭按钮放在最右侧且 App.tsx 已全局传入", () => {
    expect(drawerConfig.closable).toEqual({ placement: "end" });
    const app = readFileSync(resolve(process.cwd(), "src/app/App.tsx"), "utf8");
    expect(app).toContain("drawer={drawerConfig}");

    render(
      <ConfigProvider theme={theme} drawer={drawerConfig}>
        <FormDrawer open title="新建环境" onClose={() => undefined} onSubmit={() => undefined}>
          <p>抽屉内容</p>
        </FormDrawer>
      </ConfigProvider>,
    );
    const dialog = screen.getByRole("dialog");
    const header = dialog.querySelector(".ant-drawer-header");
    const titleWrap = header?.querySelector(".ant-drawer-header-title");
    const closeBtn = header?.querySelector(".ant-drawer-close");
    expect(titleWrap).toBeTruthy();
    expect(closeBtn).toBeTruthy();
    expect(closeBtn?.classList.contains("ant-drawer-close-end")).toBe(true);
    // 关闭按钮不在左侧 .ant-drawer-header-title 内，而是位于其后（最右端）
    expect(titleWrap?.contains(closeBtn ?? null)).toBe(false);
    expect((titleWrap!.compareDocumentPosition(closeBtn!) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0).toBe(true);
  });

  it("overrides.css、global.css 与 layout.module.css 符合表头 40px、状态点形状、等宽行高与陶土色焦点环约定", () => {
    const overrides = readFileSync(resolve(process.cwd(), "src/design/overrides.css"), "utf8");
    expect(overrides).toContain("padding-block: 9.5px !important;");
    expect(overrides).toContain(".ant-table-wrapper .ant-table-thead .ant-checkbox-wrapper");
    expect(overrides).toContain(".ant-badge.ant-badge-status .ant-badge-status-dot");
    expect(overrides).toContain("transform: rotate(45deg) scale(0.9)");
    expect(overrides).toContain("animation: hi-spin 1s linear infinite");
    expect(overrides).toContain(".ant-badge.ant-badge-status .ant-badge-status-processing::after");

    const globalCss = readFileSync(resolve(process.cwd(), "src/design/global.css"), "utf8");
    expect(globalCss).toMatch(/\.hi-mono\s*\{[^}]*line-height:\s*var\(--hi-line-height-label\)/);

    const layoutCss = readFileSync(resolve(process.cwd(), "src/foundation/layout/layout.module.css"), "utf8");
    expect(layoutCss).toContain(".sideToggle:focus-visible { outline: 2px solid var(--hi-color-accent);");
    expect(layoutCss).not.toContain("outline: 2px solid var(--hi-color-primary)");

    const sideListCss = readFileSync(resolve(process.cwd(), "src/foundation/nav/sideList.module.css"), "utf8");
    expect(sideListCss).not.toContain("outline: 2px solid var(--hi-color-primary)");
    expect(sideListCss).toContain("outline: 2px solid var(--hi-color-accent)");

    const sideTreeCss = readFileSync(resolve(process.cwd(), "src/foundation/nav/sideTree.module.css"), "utf8");
    expect(sideTreeCss).not.toContain("outline: 2px solid var(--hi-color-primary)");
    expect(sideTreeCss).toContain("outline: 2px solid var(--hi-color-accent)");
  });
});
