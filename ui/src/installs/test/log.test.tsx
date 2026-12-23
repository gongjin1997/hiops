// 日志：分段到达、颜色、进度条、太长时丢掉前面的。
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import { createLogReader, LogLines, plainText } from "../log";

afterEach(cleanup);
const E = String.fromCharCode(27);

it("一行分两段到也只算一行，颜色不会被切坏", () => {
  const read = createLogReader();
  read(`开始\n${E}[38;5;1`);
  const log = read(`9m蓝色${E}[0m 完\n`);
  expect(plainText(log)).toBe("开始\n蓝色 完\n");
  render(<pre><LogLines log={log} /></pre>);
  expect(screen.getByText("蓝色").style.color).toBe("rgb(0, 0, 175)");
  expect(document.querySelector("pre")!.textContent).toBe("开始\n蓝色 完\n");
});

it("进度条在最后一行上变，写完了只留最后的样子", () => {
  const read = createLogReader();
  expect(plainText(read("下载\n10%\r"))).toBe("下载\n10%");
  expect(plainText(read("55%\r"))).toBe("下载\n55%");
  expect(plainText(read("100%\n完成\n"))).toBe("下载\n100%\n完成\n");
});

it("太长时丢掉最前面的，记着丢过", () => {
  const read = createLogReader(10);
  expect(read("12345\n").dropped).toBe(false);
  const log = read("67890\n");
  expect(log.dropped).toBe(true);
  expect(plainText(log)).toBe("67890\n");
});
