// 终端输出：xterm-256color 的颜色和字形、回车覆盖、清行，以及只去掉不解释的控制码。
import { describe, expect, it } from "vitest";
import { tokens } from "@/design/tokens";
import { contrast, createAnsiParser } from "../ansi";

const E = String.fromCharCode(27);
const sgr = (code: string, text: string) => `${E}[${code}m${text}${E}[0m`;
const parse = (line: string) => createAnsiParser()(line);
const style = (code: string) => parse(sgr(code, "x")).spans?.[0].style;
const nums = (css: string) => css.match(/\d+/g)!.map(Number) as unknown as readonly [number, number, number];
const hex = (v: string) => [1, 3, 5].map((i) => Number.parseInt(v.slice(i, i + 2), 16)) as unknown as readonly [number, number, number];
const PAPER = hex(tokens["color-fill-1"]);

describe("颜色和字形", () => {
  it("没有控制码的行原样返回，不生成分段", () => {
    expect(parse("plain 日志\t1")).toEqual({ text: "plain 日志\t1" });
  });
  it("16 色取令牌；亮色 90–97 与 8–15 号相同", () => {
    expect(nums(style("31")!.color!)).toEqual([...hex(tokens["term-red"])]);
    expect(style("92")).toEqual(style("38;5;10"));
  });
  it("256 色：色块和灰阶；真彩色；分号和冒号两种写法结果相同", () => {
    expect(nums(style("38;5;19")!.color!)).toEqual([0, 0, 175]);
    expect(nums(style("38;5;236")!.color!)).toEqual([48, 48, 48]);
    expect(nums(style("38;2;120;20;60")!.color!)).toEqual([120, 20, 60]);
    expect(style("38:2::120:20:60")).toEqual(style("38;2;120;20;60"));
    expect(style("38:5:19")).toEqual(style("38;5;19"));
  });
  it("按深色终端选的颜色在浅色底上也看得清：全部 256 色作文字、作底色都不低于 4.5:1", () => {
    for (let n = 0; n < 256; n++) {
      expect(contrast(nums(style(`38;5;${n}`)!.color!), PAPER), `文字 ${n}`).toBeGreaterThanOrEqual(4.5);
      for (const code of [`48;5;${n}`, `37;48;5;${n}`, `7;38;5;${n}`, `2;38;5;${n}`]) {
        const st = style(code)!;
        expect(contrast(nums(st.color!), st.background ? nums(st.background) : PAPER), code).toBeGreaterThanOrEqual(4.5);
      }
    }
  });
  it("加粗、变暗、斜体、下划线、删除线、反色，以及各自的关闭", () => {
    expect(style("1;3;4;9")).toEqual({ bold: true, italic: true, underline: true, strike: true });
    expect(style("7")).toMatchObject({ background: "rgb(31, 30, 28)" });
    expect(parse(`${E}[1;4mA${E}[22;24mB`).spans?.map((s) => s.style)).toEqual([{ bold: true, underline: true }, undefined]);
    expect(parse(`${E}[31mA${E}[39mB`).spans?.[1].style).toBeUndefined();
  });
  it("颜色延续到后面的行，直到重置", () => {
    const next = createAnsiParser();
    const red = next(`${E}[31mfirst`).spans?.[0].style;
    expect(next("second").spans?.[0].style).toBe(red);
    expect(next(`${E}[mthird`)).toEqual({ text: "third" });
  });
  it("没写完的一行先看一眼：颜色不带到后面去", () => {
    const next = createAnsiParser();
    expect(next(`${E}[31m45%`, true).spans).toHaveLength(1);
    expect(next("plain")).toEqual({ text: "plain" });
  });
  it("隐藏文字照常显示：日志里不能有看不见的内容", () => {
    expect(parse(sgr("8", "rm -rf /data"))).toEqual({ text: "rm -rf /data" });
  });
});

describe("光标移动", () => {
  it("回车覆盖：进度条只留最后的样子，短的盖不满时留下原来的尾巴", () => {
    expect(parse("10%\r55%\r100%").text).toBe("100%");
    expect(parse("abcdef\rXY").text).toBe("XYcdef");
    expect(parse("done\r").text).toBe("done");
  });
  it("清行和移动光标", () => {
    expect(parse(`downloading 45%\r${E}[Kdone`).text).toBe("done");
    expect(parse(`abc${E}[2Dx`).text).toBe("axc");
    expect(parse(`abc${E}[5Gx`).text).toBe("abc x");
    expect(parse("abd\bc").text).toBe("abc");
  });
  it("中文占两列，覆盖后不错位", () => {
    expect(parse("下载中 10%\r下载中 90%").text).toBe("下载中 90%");
  });
  it("异常大的光标位置不会撑出一长行空格", () => {
    expect(parse(`${E}[99999999Cx`).text.length).toBeLessThanOrEqual(1001);
  });
});

describe("其余控制码只去掉", () => {
  it("标题、超链接、字符集、私有模式、没写完的序列", () => {
    expect(parse(`${E}]0;title${String.fromCharCode(7)}ok`).text).toBe("ok");
    expect(parse(`${E}]8;;https://a.example${E}\\link${E}]8;;${E}\\`).text).toBe("link");
    expect(parse(`${E}(Bok${E}[?25l${E}[>4;2m!`)).toEqual({ text: "ok!" });
    expect(parse(`ok${E}[31`).text).toBe("ok");
    expect(parse("a" + String.fromCharCode(0) + "b").text).toBe("ab");
  });
});
