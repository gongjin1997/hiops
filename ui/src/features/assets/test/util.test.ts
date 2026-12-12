// 资产管理纯辅助函数的单元测试。
import { describe, expect, it } from "vitest";
import {
  agentTone,
  buildCsv,
  buildEnrollCommand,
  enrollmentTone,
  formatMemoryBytes,
  isValidIpAddress,
  isValidModelCode,
  isValidSha256,
  lifecycleTone,
  splitLines,
} from "../util";

describe("assets/util", () => {
  it("validates IPv4 and IPv6 addresses", () => {
    expect(isValidIpAddress("10.18.0.12")).toBe(true);
    expect(isValidIpAddress("255.255.255.0")).toBe(true);
    expect(isValidIpAddress("fe80::1")).toBe(true);
    expect(isValidIpAddress("256.0.0.1")).toBe(false);
    expect(isValidIpAddress("not-an-ip")).toBe(false);
    expect(isValidIpAddress("")).toBe(false);
  });

  it("validates SHA-256 and model code", () => {
    expect(isValidSha256("a".repeat(64))).toBe(true);
    expect(isValidSha256("A1".repeat(32))).toBe(true);
    expect(isValidSha256("a".repeat(63))).toBe(false);
    expect(isValidSha256("z".repeat(64))).toBe(false);

    expect(isValidModelCode("host_server_01")).toBe(true);
    expect(isValidModelCode("1bad")).toBe(false);
    expect(isValidModelCode("a")).toBe(false);
    expect(isValidModelCode("bad-code")).toBe(false);
  });

  it("formats memory bytes and status tones", () => {
    expect(formatMemoryBytes(undefined)).toBe("");
    expect(formatMemoryBytes(512 * 1024 * 1024)).toBe("512 MiB");
    expect(formatMemoryBytes(4 * 1024 * 1024 * 1024)).toBe("4.0 GiB");
    expect(formatMemoryBytes(32 * 1024 * 1024 * 1024)).toBe("32 GiB");

    expect(lifecycleTone("active")).toBe("success");
    expect(lifecycleTone("maintenance")).toBe("warning");
    expect(lifecycleTone("planned")).toBe("processing");
    expect(lifecycleTone("retired")).toBe("neutral");

    expect(agentTone("online")).toBe("success");
    expect(agentTone("offline")).toBe("error");
    expect(enrollmentTone("claimed")).toBe("processing");
  });

  it("escapes CSV cells and mitigates spreadsheet formula injection", () => {
    const csv = buildCsv(["主机名", "说明"], [
      ["app-01", "hello, \"world\""],
      ["=CMD()", "+SUM(A1:A2)"],
    ]);
    expect(csv.startsWith("\uFEFF")).toBe(true);
    expect(csv).toContain("\"hello, \"\"world\"\"\"");
    expect(csv).toContain("'=CMD()");
    expect(csv).toContain("'+SUM(A1:A2)");
  });

  it("splits deduplicated lines and builds file-based enroll command", () => {
    expect(splitLines("10.0.0.1/24\n\n 10.0.0.1/24 \r\n10.0.1.0/24")).toEqual(["10.0.0.1/24", "10.0.1.0/24"]);

    const httpCmd = buildEnrollCommand("http://10.0.0.5:8080", "web-01", "10.0.0.11", "prod");
    expect(httpCmd).toContain("--allow-http");
    expect(httpCmd).toContain("--token-file ./enroll-token.txt");
    expect(httpCmd).not.toContain("--token ");

    const httpsCmd = buildEnrollCommand("https://ops.example.com", "web-01", "10.0.0.11", "prod");
    expect(httpsCmd).not.toContain("--allow-http");
  });
});
