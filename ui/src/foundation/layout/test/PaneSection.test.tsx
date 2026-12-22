// 底座 PaneSection、PaneFill、LogPane（DESIGN.md 3.4 卡片的结构）：栏里的一段内容、填满余下高度的一块、执行详情的右栏，都只有一层容器。
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render } from "@testing-library/react";
import { LogPane, PaneFill, PaneSection } from "@/foundation";

afterEach(cleanup);

describe("PaneSection 栏里的一段内容", () => {
  it("只包一层，子元素直接排在里面，不再给页面留写内边距的口子", () => {
    const { container } = render(
      <PaneSection>
        <h5>基本信息</h5>
        <p>说明</p>
      </PaneSection>,
    );
    expect(container.children).toHaveLength(1);
    const box = container.firstElementChild as HTMLElement;
    expect(box.tagName).toBe("DIV");
    expect(box.className).toMatch(/paneSection/);
    expect([...box.children].map((c) => c.tagName)).toEqual(["H5", "P"]);
    // 不接受页面传进来的样式：内边距、间距只由底座决定
    expect(box.getAttribute("style")).toBeNull();
  });
});

describe("PaneFill 栏里填满余下高度的一块", () => {
  it("接在 PaneSection 后面，只包一层，编辑器直接放在里面", () => {
    const { container } = render(
      <>
        <PaneSection><h5>application.yml</h5></PaneSection>
        <PaneFill><pre aria-label="内容">a: 1</pre></PaneFill>
      </>,
    );
    const [section, fill] = [...container.children] as HTMLElement[];
    expect(section.className).toMatch(/paneSection/);
    expect(fill.tagName).toBe("DIV");
    expect(fill.className).toMatch(/paneFill/);
    expect([...fill.children].map((c) => c.tagName)).toEqual(["PRE"]);
    expect(fill.getAttribute("style")).toBeNull();
  });
});

describe("LogPane 执行详情的右栏", () => {
  it("只包一层，上面是一段内容，下面直接接日志", () => {
    const { container } = render(
      <LogPane>
        <PaneSection><h5>执行进度</h5></PaneSection>
        <pre>开始执行</pre>
      </LogPane>,
    );
    expect(container.children).toHaveLength(1);
    const box = container.firstElementChild as HTMLElement;
    expect(box.className).toMatch(/logPane/);
    expect(box.children).toHaveLength(2);
    expect(box.lastElementChild?.tagName).toBe("PRE");
  });
});
