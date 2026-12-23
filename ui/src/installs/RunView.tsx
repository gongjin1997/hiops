// 一次执行的过程：左边是步骤，右边是选中那一步的日志。没有点过时自动跟着最新的一步走。
import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Select, Steps } from "antd";
import { api } from "@/lib/api";
import { duration } from "@/lib/format";
import type { Log, Run, Task } from "@/lib/types";
import { CopyButton, State, TaskState } from "@/app/ui";
import { createLogReader, LogLines, plainText } from "./log";
import s from "./installs.module.css";

const doing = (t: Task) => t.status === "running" || t.status === "pending";
const settled = (t: Task) => t.status === "success" || t.status === "skipped";

/** 现在最该看哪一件：失败的、正在做的、轮到了的，都没有就看最后做完的。 */
export function focusOf(tasks: Task[]): Task | undefined {
  return tasks.find((t) => t.status === "failed") ?? tasks.find((t) => t.status === "running") ?? tasks.find((t) => t.status === "pending")
    ?? tasks.filter((t) => t.startedAt).at(-1) ?? tasks[0];
}

function stepState(tasks: Task[]): "wait" | "process" | "finish" | "error" {
  if (tasks.some((t) => t.status === "failed")) return "error";
  if (tasks.some(doing)) return "process";
  if (tasks.length && tasks.every(settled)) return "finish";
  return tasks.some(settled) && !tasks.some((t) => t.status === "canceled") ? "process" : "wait";
}

function stepNote(tasks: Task[]): string {
  if (!tasks.length) return "没有机器要做";
  const start = Math.min(...tasks.map((t) => t.startedAt ?? Infinity)), end = Math.max(...tasks.map((t) => t.finishedAt ?? 0));
  const count = tasks.length > 1 ? `${tasks.filter(settled).length}/${tasks.length} 台` : "";
  const state = stepState(tasks);
  if (tasks.every((t) => t.status === "skipped")) return "已跳过";
  if (tasks.some((t) => t.status === "canceled")) return [count, "已停止"].filter(Boolean).join(" · ");
  if (state === "wait") return count && `${tasks.length} 台`;
  return [count, state === "process" ? "" : duration(end - start)].filter(Boolean).join(" · ");
}

export function RunView({ run }: { run: Run }) {
  const tasks = run.tasks ?? [];
  const [picked, setPicked] = useState<number | null>(null);
  const active = run.status === "running" || run.status === "stopping";
  useEffect(() => { if (active) setPicked(null); }, [active]); // 重试以后重新跟着走
  const task = tasks.find((t) => t.id === picked) ?? focusOf(tasks);
  const inStep = (i: number) => tasks.filter((t) => t.step === i);
  const peers = task ? inStep(task.step) : [];
  return (
    <div className={s.run}>
      <div className={s.runSteps}>
        <Steps orientation="vertical" size="small" current={task?.step ?? 0} onChange={(i) => setPicked(focusOf(inStep(i))?.id ?? null)}
          items={run.steps.map((x, i) => ({
            title: <span className={i === task?.step ? s.picked : undefined}>{x.name}</span>, content: stepNote(inStep(i)), status: stepState(inStep(i)), disabled: !inStep(i).length,
          }))} />
      </div>
      {task ? (
        <TaskLog key={`${task.id}.${task.attempt}`} task={task}>
          {peers.length > 1 ? (
            <Select aria-label="看哪台机器" value={task.id} onChange={setPicked} popupMatchSelectWidth={false}
              options={peers.map((t) => ({ value: t.id, label: <span className={s.option}>{t.hostName}<TaskState value={t.status} /></span> }))} />
          ) : <><span>{task.hostName} <span className="hi-hint">{task.hostIp}</span></span><TaskState value={task.status} /></>}
        </TaskLog>
      ) : <State title="没有机器要做" />}
    </div>
  );
}

const tail = -256 * 1024; // 日志很长时先看最后这些

/** 一件活的日志。children 放在日志上面那一行。 */
function TaskLog({ task, children }: { task: Task; children: ReactNode }) {
  const running = task.status === "running";
  const ref = useRef<HTMLPreElement>(null);
  const stick = useRef(true);
  const [read] = useState(() => createLogReader());
  const at = useRef({ next: tail, cut: false });
  const query = useQuery({
    queryKey: ["log", task.id, task.attempt, task.status],
    queryFn: async ({ signal }) => {
      for (;;) {
        const from = at.current.next;
        const part = await api.get<Log>(`/tasks/${task.id}/log?attempt=${task.attempt}&from=${from}`, signal);
        const cut = at.current.cut || (from < 0 && part.size > -tail);
        at.current = { next: part.next, cut };
        const log = read(part.text);
        if (part.next >= part.size || part.next === from) return { ...log, cut: cut || log.dropped }; // 一次给不完的接着要
      }
    },
    enabled: !!task.startedAt, refetchInterval: running ? 1000 : false, structuralSharing: false, placeholderData: (before) => before,
  });
  const log = query.data;
  const some = !!log && (log.blocks.length > 0 || log.last.text !== "");
  useLayoutEffect(() => { if (stick.current && ref.current) ref.current.scrollTop = ref.current.scrollHeight; }, [log]);
  const empty = () => {
    if (task.status === "waiting") return <State title="还没轮到这一步" />;
    if (task.status === "pending" && !task.online) return <State title={`${task.hostName} 离线了`}>它上线后会自动接着做。要是回不来了，可以停止，再从安装里去掉这台机器。</State>;
    if (task.status === "pending") return <State title={task.busy ? `${task.hostName} 正在忙“${task.busy}”` : "等机器来领"}>{task.busy && "一台机器同一时间只做一件事，做完就轮到这里。"}</State>;
    if (task.status === "canceled") return <State title="没有做，已经停止" />;
    if (running) return <State title="正在执行，还没有输出" />;
    return <State title={query.isFetching ? "正在读日志" : "这一步没有输出"} />;
  };
  return (
    <div className={s.runLog}>
      <div className={s.runBar}><div className={s.runHost}>{children}</div>{some && <CopyButton text={() => Promise.resolve(plainText(log))} label="复制日志" />}</div>
      {running && !task.online && (
        <div className={s.cut}>{task.hostName} 断线了。脚本在机器上照常跑，连上以后日志和结果会补过来。机器回不来了的话，点“停止”，再点一次就不等它了。</div>
      )}
      {some && log.cut && (
        <div className={s.cut}>前面的日志太长，这里只有最后一段。<a className="hi-link" href={`/api/tasks/${task.id}/log.txt?attempt=${task.attempt}`} download>下载全部</a></div>
      )}
      {some ? (
        <pre ref={ref} className={s.log} tabIndex={0} aria-label="日志" onScroll={(e) => {
          const el = e.currentTarget;
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24; // 往上翻着看时不要拽回底部
        }}><LogLines log={log} /></pre>
      ) : empty()}
    </div>
  );
}
