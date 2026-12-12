// 运维作业纯辅助函数单元测试。
import { describe, expect, it } from "vitest";
import { execStatusTone, isValidAbsolutePath, parseOctalMode, scriptCodeLanguage, scriptStatusTone } from "../util";

describe("ops/util", () => {
  it("validates absolute paths and rejects traversal", () => {
    expect(isValidAbsolutePath("/etc/app/config.ini")).toBe(true);
    expect(isValidAbsolutePath("/var/log/a.log")).toBe(true);
    expect(isValidAbsolutePath("relative/path")).toBe(false);
    expect(isValidAbsolutePath("/etc/../passwd")).toBe(false);
    expect(isValidAbsolutePath("/")).toBe(false);
  });

  it("parses octal file modes safely", () => {
    expect(parseOctalMode("0644")).toBe(0o644);
    expect(parseOctalMode("755")).toBe(0o755);
    expect(parseOctalMode("999")).toBe(0o644);
  });

  it("maps script languages and execution status tones", () => {
    expect(scriptCodeLanguage("python")).toBe("python");
    expect(scriptCodeLanguage("python3")).toBe("python");
    expect(scriptCodeLanguage("shell")).toBe("shell");
    expect(scriptCodeLanguage(undefined)).toBe("shell");

    expect(execStatusTone("succeeded")).toBe("success");
    expect(execStatusTone("unconfirmed")).toBe("warning");
    expect(execStatusTone("manual_intervention")).toBe("error");
    expect(scriptStatusTone("approved")).toBe("success");
    expect(scriptStatusTone("revoked")).toBe("error");
  });
});
