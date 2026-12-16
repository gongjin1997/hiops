import { useState } from "react";
import { Button } from "antd";
import { Download } from "lucide-react";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { exportRows, Report } from "./Report";
import { Setup } from "./Setup";
import { useHostInspection } from "./useHostInspection";
import type { Access } from "./useScope";
import type { Row } from "./results";
import L from "./messages.json";
import s from "../assets.module.css";

function Progress({ rows }: { rows: Row[] }) {
  const returned = rows.filter(r => r.checkedAt).length;
  const pending = rows.filter(r => r.outcome === "pending" || r.outcome === "unchecked").length;
  const failed = rows.filter(r => r.outcome === "failed").length;
  const missing = rows.filter(r => r.outcome === "missing").length;
  const unverified = rows.filter(r => r.outcome === "ok" && r.file === "unchecked").length;
  const complete = rows.filter(r => r.checkedAt && r.outcome !== "unchecked" &&
    !(r.outcome === "ok" && r.file === "unchecked")).length;
  return <HStack role="status" aria-label={L.progressLabel}>
    <strong>{complete} / {rows.length} {L.complete}</strong>
    <Sub>{L.returned} {returned} {L.count}</Sub>
    {!!pending && <Sub>{L.skipped} {pending} {L.count}</Sub>}
    {!!unverified && <Sub>{L.fileResults} {unverified} {L.count}</Sub>}
    {!!failed && <Sub>{L.responseFail} {failed} {L.count}</Sub>}
    {!!missing && <Sub>{L.noReply} {missing} {L.count}</Sub>}
  </HStack>;
}

export function HostInspection({ env, allowed, back }: Access & { back: () => void }) {
  const [editing, edit] = useState(true);
  const { run, start, recheck, stop, error, reset } = useHostInspection({ env, allowed });
  return <div className={s.hexBody}>
    <HStack justify="between">
      <HStack>
        <strong>{L.title}</strong>
        {run && <Progress rows={run.rows} />}
      </HStack>
      <HStack>
        {run?.busy ? <Button onClick={stop}>{L.stop}</Button> : <>
          {run && <Button icon={<Download size={14} aria-hidden />} onClick={() => {
            if (allowed()) exportRows(run.rows);
          }}>{L.export}</Button>}
          {!editing && <Button type="primary" onClick={() => { reset(); edit(true); }}>{L.retake}</Button>}
        </>}
        <Button onClick={back}>{L.back}</Button>
      </HStack>
    </HStack>
    {editing && <Setup env={env} allowed={allowed} onClose={back}
      onRun={(hosts, file) => { if (allowed()) { edit(false); start(hosts, file); } }} />}
    {error && <Notice type="error">{error}</Notice>}
    {run && <VStack>
      {run.busy && <Notice>{run.file ? L.stage : L.stageHost} {L.abort}</Notice>}
      {run.stopped && <Notice type="warning">{L.stopped}</Notice>}
      {run.error && <Notice type="error" title={L.batchError}>{run.error}</Notice>}
      {run.rows.some(r => r.blocked) && <Notice type="warning">{L.blockedHint}</Notice>}
      {run.file && <Sub>{L.fileAlert}</Sub>}
      <Report rows={run.rows} busy={run.busy} recheck={recheck} />
    </VStack>}
  </div>;
}
