// 手机布局（DESIGN.md 3.6）：底座按视口宽度改排，业务页面不用各自判断。
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Button, ConfigProvider } from "antd";
import { msg } from "@/i18n";
import { MemoryRouter } from "react-router";
import { DataTable, DescriptionList, LOADED, SectionNav, SplitPanel, type Column } from "@/foundation";
import { Toolbar } from "../../toolbar/Toolbar";
import { PHONE_QUERY, usePhone, useViewportMarks } from "@/lib/compat/useMedia";

let phone = true;
function stubMedia() {
  vi.stubGlobal("matchMedia", (query: string) => ({
    // 手机断点和“整页滚动”都按 max-width 767 判断
    matches: phone && query.includes("max-width: 767px"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }));
}

beforeEach(() => { phone = true; stubMedia(); });
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function Probe() {
  return <span>{usePhone() ? "phone" : "desk"}</span>;
}

it("usePhone 跟着视口断点走", () => {
  expect(PHONE_QUERY).toBe("(max-width: 767px)");
  render(<Probe />);
  expect(screen.getByText("phone")).toBeTruthy();
  cleanup();
  phone = false;
  render(<Probe />);
  expect(screen.getByText("desk")).toBeTruthy();
});

function Marks() {
  useViewportMarks();
  return null;
}

it("视口档位挂到 <html> 上供业务样式用：手机两个标记都有，桌面都没有，卸载后清掉", () => {
  const root = document.documentElement;
  const view = render(<Marks />);
  expect(root.hasAttribute("data-hi-flow")).toBe(true);
  expect(root.hasAttribute("data-hi-phone")).toBe(true);
  view.unmount();
  expect(root.hasAttribute("data-hi-flow")).toBe(false);
  expect(root.hasAttribute("data-hi-phone")).toBe(false);
  phone = false;
  render(<Marks />);
  expect(root.hasAttribute("data-hi-flow")).toBe(false);
  expect(root.hasAttribute("data-hi-phone")).toBe(false);
});

it("分栏卡片在手机上改成上下排：没有拖动线，侧栏在前；侧栏在右时排到后面", () => {
  const view = render(<SplitPanel side={<div>侧栏</div>}><div>主栏</div></SplitPanel>);
  const panes = [...view.container.querySelectorAll("[data-split-pane]")].map((el) => el.getAttribute("data-split-pane"));
  expect(panes).toEqual(["side", "main"]);
  expect(view.container.querySelector(".ant-splitter-bar")).toBeNull();
  cleanup();
  const end = render(<SplitPanel side={<div>侧栏</div>} sidePosition="end"><div>主栏</div></SplitPanel>);
  expect([...end.container.querySelectorAll("[data-split-pane]")].map((el) => el.getAttribute("data-split-pane"))).toEqual(["main", "side"]);
});

it("工具栏在手机上把两个以上的下拉筛选收进“更多筛选”，搜索框和操作都还在", () => {
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <Toolbar
        search={{ value: "", onChange: () => undefined, placeholder: "搜索主机" }}
        filters={[
          { key: "status", label: "状态", value: undefined, onChange: () => undefined, options: [{ value: "a", label: "甲" }] },
          { key: "kind", label: "类型", value: undefined, onChange: () => undefined, options: [{ value: "b", label: "乙" }] },
        ]}
        onRefresh={() => undefined}
        actions={<Button type="primary">新建</Button>}
      />
    </ConfigProvider>,
  );
  expect(screen.getByPlaceholderText("搜索主机")).toBeTruthy();
  expect(screen.getByRole("button", { name: new RegExp(msg.common.moreFilters) })).toBeTruthy();
  expect(screen.queryByRole("combobox", { name: "状态" })).toBeNull();
  expect(screen.getByRole("button", { name: "新建" })).toBeTruthy();
});

it("手机上只有一个下拉筛选，或页面自带更多筛选时不收，免得出现两个“更多筛选”", () => {
  const status = { key: "status", label: "状态", value: undefined, onChange: () => undefined, options: [{ value: "a", label: "甲" }] };
  const kind = { ...status, key: "kind", label: "类型" };
  const view = render(<Toolbar filters={[status]} />);
  expect(screen.queryByRole("button", { name: new RegExp(msg.common.moreFilters) })).toBeNull();
  view.unmount();
  render(<Toolbar filters={[status, kind]} moreFilters={<button type="button">自带筛选</button>} />);
  expect(screen.queryByRole("button", { name: new RegExp(msg.common.moreFilters) })).toBeNull();
  expect(screen.getByRole("button", { name: "自带筛选" })).toBeTruthy();
});

interface Row { id: string; name: string; ip: string }
const COLUMNS: Column<Row>[] = [
  { key: "name", title: "主机名", dataIndex: "name" },
  { key: "ip", title: "地址", dataIndex: "ip" },
];

it("表格在手机上不固定首列，分页用简洁样式", () => {
  const view = render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
    />,
  );
  expect(view.container.querySelector(".ant-table-cell-fix-left, .ant-table-cell-fix-start")).toBeNull();
  expect(view.container.querySelector(".ant-pagination-simple")).not.toBeNull();
  cleanup();
  phone = false;
  const desk = render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
    />,
  );
  expect(desk.container.querySelector(".ant-table-cell-fix-left, .ant-table-cell-fix-start")).not.toBeNull();
  expect(desk.container.querySelector(".ant-pagination-simple")).toBeNull();
});

it("分区导航在手机上是横向一行链接：选中项带 aria-current，组之间有分隔，计数跟在名称后", () => {
  const groups = [
    { items: [{ key: "a", label: "概览", to: "/x/a" }, { key: "b", label: "成员", to: "/x/b", count: 3 }] },
    { title: "资源", items: [{ key: "c", label: "应用", to: "/x/c" }] },
  ];
  const view = render(<MemoryRouter><SectionNav label="对象分区" active="b" groups={groups} /></MemoryRouter>);
  const nav = screen.getByRole("navigation", { name: "对象分区" });
  expect(nav.querySelector(".ant-menu")).toBeNull();
  const links = screen.getAllByRole("link");
  expect(links.map((a) => a.getAttribute("href"))).toEqual(["/x/a", "/x/b", "/x/c"]);
  expect(screen.getByRole("link", { name: /成员/ }).getAttribute("aria-current")).toBe("page");
  expect(screen.getByRole("link", { name: /成员/ }).textContent).toBe("成员3");
  expect(nav.querySelectorAll("[aria-hidden]").length).toBe(1);
  view.unmount();
  phone = false;
  render(<MemoryRouter><SectionNav label="对象分区" active="b" groups={groups} /></MemoryRouter>);
  expect(screen.getByRole("navigation", { name: "对象分区" }).querySelector(".ant-menu")).not.toBeNull();
});

it("描述列表写死的列数在手机上最多 2 列", () => {
  const items = ["甲", "乙", "丙", "丁"].map((k) => ({ label: k, value: k + "值" }));
  const rows = () => document.querySelectorAll(".ant-descriptions-row").length;
  const view = render(<DescriptionList columns={4} items={items} />);
  // 竖排：每行“标签一行 + 值一行”；4 项 2 列就是 2 行，各两条
  expect(rows()).toBe(4);
  view.unmount();
  phone = false;
  render(<DescriptionList columns={4} items={items} />);
  expect(rows()).toBe(2);
});
