import { expect, it } from "vitest";
import type { Task, TaskStatus } from "@/lib/types";
import { focusOf } from "../RunView";

const tasks = (...all: TaskStatus[]): Task[] => all.map((status, id) => ({
  id, step: id, hostId: "", hostName: "", hostIp: "", online: true, role: "", status, attempt: 1, error: "", startedAt: ["waiting", "pending", "canceled"].includes(status) ? null : 1, finishedAt: null,
}));

it("默认看最该看的一件：失败的、正在做的、轮到了的、最后做完的", () => {
  expect(focusOf(tasks("success", "failed", "running"))?.id).toBe(1);
  expect(focusOf(tasks("success", "pending", "running"))?.id).toBe(2);
  expect(focusOf(tasks("success", "pending", "waiting"))?.id).toBe(1);
  expect(focusOf(tasks("success", "success", "canceled"))?.id).toBe(1);
  expect(focusOf(tasks("waiting", "waiting"))?.id).toBe(0);
  expect(focusOf([])).toBeUndefined();
});
