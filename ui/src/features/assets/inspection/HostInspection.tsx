import { useState } from "react";
import { Button, Flex } from "antd";
import { Download } from "lucide-react";
import { exportRows, Report } from "./Report";
import { Setup } from "./Setup";
import { useHostInspection } from "./useHostInspection";
import type { Access } from "./useScope";
import type { Row } from "./results";
import L from "./messages.json";
import s from "../assets.module.css";
import { Hint, Notice } from "@/foundation";

function Progress({ rows }: { rows: Row[] }) {
  const returned = rows.filter(r => r.checkedAt).length;
  const pending = rows.filter(r => r.outcome === "pending" || r.outcome === "unchecked").length;
  const failed = rows.filter(r => r.outcome === "failed").length;
  const missing = rows.filter(r => r.outcome === "missing").length;
  const unverified = rows.filter(r => r.outcome === "ok" && r.file === "unchecked").length;
  const complete = rows.filter(r => r.checkedAt && r.outcome !== "unchecked" &&
    !(r.outcome === "ok" && r.file === "unchecked")).length;
  return <Flex gap={8} wrap align="center" role="status" aria-label={L.progressLabel}>
    <strong>{complete} / {rows.length} {L.complete}</strong>
    <Hint>{L.returned} {returned} {L.count}</Hint>
    {!!pending && <Hint>{L.skipped} {pending} {L.count}</Hint>}
    {!!unverified && <Hint>{L.fileResults} {unverified} {L.count}</Hint>}
    {!!failed && <Hint>{L.responseFail} {failed} {L.count}</Hint>}
    {!!missing && <Hint>{L.noReply} {missing} {L.count}</Hint>}
  </Flex>;
}

export function HostInspection({ env, allowed, back }: Access & { back: () => void }) {
  const [editing, edit] = useState(true);
  const { run, start, recheck, stop, error, reset } = useHostInspection({ env, allowed });
  return <div className={s.hexBody}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <Flex gap={8} wrap align="center">
        <strong>{L.title}</strong>
        {run && <Progress rows={run.rows} />}
      </Flex>
      <Flex gap={8} wrap align="center">
        {run?.busy ? <Button onClick={stop}>{L.stop}</Button> : <>
          {run && <Button icon={<Download size={14} aria-hidden />} onClick={() => {
            if (allowed()) exportRows(run.rows);
          }}>{L.export}</Button>}
          {!editing && <Button type="primary" onClick={() => { reset(); edit(true); }}>{L.retake}</Button>}
        </>}
        <Button onClick={back}>{L.back}</Button>
      </Flex>
    </Flex>
    {editing && <Setup env={env} allowed={allowed} onClose={back}
      onRun={(hosts, file) => { if (allowed()) { edit(false); start(hosts, file); } }} />}
    {error && <Notice type="error">{error}</Notice>}
    {run && <Flex vertical gap={16}>
      {run.busy && <Notice>{run.file ? L.stage : L.stageHost} {L.abort}</Notice>}
      {run.stopped && <Notice type="warning">{L.stopped}</Notice>}
      {run.error && <Notice type="error" title={L.batchError}>{run.error}</Notice>}
      {run.rows.some(r => r.blocked) && <Notice type="warning">{L.blockedHint}</Notice>}
      {run.file && <Hint>{L.fileAlert}</Hint>}
      <Report rows={run.rows} busy={run.busy} recheck={recheck} />
    </Flex>}
  </div>;
}
