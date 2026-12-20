// 发布与编排纯辅助函数单元测试。
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { statusOf } from "@/lib/status";
import {
  defaultLocalStart,
  flowEventsToLogLines,
  formatLocalStartDisplay,
  hasWorkflowCycle,
  isValidSlug,
  releaseEventsToLogLines,
  timezoneLabel,
} from "../util";

describe("release/util", () => {
  it("validates application and step slugs", () => {
    expect(isValidSlug("billing-api_1")).toBe(true);
    expect(isValidSlug("0app")).toBe(true);
    expect(isValidSlug("-bad")).toBe(false);
    expect(isValidSlug("has space")).toBe(false);
  });

  it("detects DAG dependency cycles in workflow steps", () => {
    expect(
      hasWorkflowCycle([
        { key: "a", after: [] },
        { key: "b", after: ["a"] },
        { key: "c", after: ["a", "b"] },
      ]),
    ).toBe(false);

    expect(
      hasWorkflowCycle([
        { key: "a", after: ["c"] },
        { key: "b", after: ["a"] },
        { key: "c", after: ["b"] },
      ]),
    ).toBe(true);
  });

  it("formats local schedule start time without using toISOString", () => {
    const base = new Date(2026, 11, 12, 8, 15, 0);
    expect(defaultLocalStart(45, base)).toBe("2026-12-12T09:00");
  });

  it("maps status tones and release/workflow events to log lines", () => {
    expect(statusOf("release", "succeeded").tone).toBe("success");
    expect(statusOf("release", "failed").tone).toBe("error");
    expect(statusOf("change", "paused").tone).toBe("warning");

    const rLines = releaseEventsToLogLines([
      { seq: "1", kind: "task", status: "failed", progress: 50, message: "timeout", nodeId: "n1" },
      { seq: "2", kind: "release.targets_skipped", status: "queued", progress: 0, message: "已跳过 1 个节点：n2（节点环境已改变）" },
    ]);
    expect(rLines[0]?.level).toBe("error");
    expect(rLines[0]?.text).toContain("50%");
    expect(rLines[1]?.level).toBe("system");
    expect(rLines[1]?.text).toContain("[跳过节点 · 排队中]");
    expect(rLines[1]?.text).not.toContain("release.targets_skipped");

    const fLines = flowEventsToLogLines([{ seq: 2, step: "s1", action: "cancel", actor: "alice", reason: "stop" }]);
    expect(fLines[0]?.level).toBe("warn");
  });

  it("W07: maps IANA timezones to Chinese display labels and formats localStart without ISO T", () => {
    expect(timezoneLabel("Asia/Shanghai")).toContain("北京");
    expect(timezoneLabel("Asia/Shanghai")).toContain("UTC+8");
    expect(timezoneLabel("UTC")).toContain("协调世界时");
    expect(formatLocalStartDisplay("2026-12-31T02:00")).toBe("2026-12-31 02:00");
    const pageSrc = readFileSync(resolve(process.cwd(), "src/features/release/pages/SchedulesPage.tsx"), "utf8");
    expect(pageSrc).toContain("<DatePicker");
    expect(pageSrc).not.toContain('placeholder="2026-12-31T02:00"');
  });
});
