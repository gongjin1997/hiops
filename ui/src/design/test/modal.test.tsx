// 对话框的版式（DESIGN.md 5.14、theme.ts 的 modalConfig）：最高为视口高度减 124，头和脚固定，体在自己里面滚动；
// 左右 24 的内边距在头、体、脚上。jsdom 不排版，这里核对全局配置落到了每个对话框的行内样式上。
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { ConfigProvider, Modal } from "antd";
import { FormModal } from "@/foundation";
import { modalConfig, theme } from "../theme";

/** 从对话框里的一个输入框找到这个对话框的某一部分（对话框渲染在 body 上，不在 render 的容器里） */
function part(inside: string, name: string) {
  const el = screen.getByLabelText(inside).closest(".ant-modal")?.querySelector<HTMLElement>(`.ant-modal-${name}`);
  if (!el) throw new Error(`没有 .ant-modal-${name}`);
  return el.style;
}

/** jsdom 会把 calc 改写成等价的另一种写法，按它的写法比较 */
function normalized(maxHeight: string) {
  const probe = document.createElement("div");
  probe.style.maxHeight = maxHeight;
  return probe.style.maxHeight;
}

describe("对话框的版式", () => {
  it("限高、头脚固定、体内滚动，左右内边距在头体脚上", () => {
    render(
      <ConfigProvider theme={theme} modal={modalConfig}>
        <FormModal open title="编辑配置项" onClose={() => undefined} onSubmit={() => undefined}>
          <input aria-label="键" />
        </FormModal>
      </ConfigProvider>,
    );
    const container = part("键", "container");
    expect(container.display).toBe("flex");
    expect(container.flexDirection).toBe("column");
    expect(container.maxHeight).toBe(normalized("calc(100vh - 124px)"));
    expect(container.padding).toBe("20px 0px");
    expect(part("键", "header").padding).toBe("0px 24px");
    const body = part("键", "body");
    expect(body.overflowY).toBe("auto");
    expect(body.minHeight).toMatch(/^0(px)?$/);
    expect(body.padding).toBe("4px 24px");
    expect(part("键", "footer").padding).toBe("0px 24px");
  });

  it("单个对话框传 styles 时按项覆盖，没写的项仍用全局配置", () => {
    render(
      <ConfigProvider theme={theme} modal={modalConfig}>
        <Modal open footer={null} styles={{ container: { padding: 0 }, body: { padding: 0 } }}>
          <input aria-label="搜索" />
        </Modal>
      </ConfigProvider>,
    );
    const container = part("搜索", "container");
    expect(container.padding).toBe("0px");
    expect(container.maxHeight).toBe(normalized("calc(100vh - 124px)"));
    const body = part("搜索", "body");
    expect(body.padding).toBe("0px");
    expect(body.overflowY).toBe("auto");
  });

  it("应用的全局配置用的是它；手机上外边距 12，最高高度跟着改", () => {
    const app = readFileSync(resolve(process.cwd(), "src/app/App.tsx"), "utf8");
    expect(app).toContain("modal={modalConfig}");
    const overrides = readFileSync(resolve(process.cwd(), "src/design/overrides.css"), "utf8");
    const phone = overrides.slice(overrides.indexOf("@media (max-width: 767px)"));
    expect(phone).toContain(".ant-modal .ant-modal-container { max-height: calc(100vh - 24px) !important; }");
  });
});
