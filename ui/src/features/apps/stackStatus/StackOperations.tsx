import { Button, Skeleton } from "antd";
import { Link } from "react-router";
import { DataTable, LOADED, TIME_WIDTH, type Column } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { StatusDot, Tag } from "@/components/Status/Status";
import { msg } from "@/i18n";
import type { DeployStack } from "../api";
import { useOpsAccess, type Context } from "./access";
import { useOperations } from "./useOperations";
import { stateOf, type Row } from "./model";
import L from "./messages.json";

const D = msg.apps.stacks.detailPage;
const types = msg.apps.editor.ops.checkTypes;
const columns: Column<Row>[] = [
  {key:"member",title:L.member,render:(_,r)=>r.member || msg.common.empty},
  {key:"host",title:L.host,render:(_,r)=>r.host || msg.common.empty},
  {key:"check",title:L.check,render:(_,r)=><VStack gap={4}>
    {r.name}<Sub>{types[r.type]}</Sub>
  </VStack>},
  {key:"state",title:L.state,width:116,render:(_,r)=>{
    const status = stateOf(r);
    return <StatusDot tone={status.tone}>{status.label}</StatusDot>;
  }},
  {key:"checked",title:L.time,width:TIME_WIDTH,render:(_,r)=>r.at ? <Time value={r.at}/> : msg.common.empty},
];

export function StackOperations({env,id,stack}:{env:string;id:string;stack:DeployStack}) {
  const access = useOpsAccess(env,id,stack);
  if (!access) return <Notice type="warning">{L.denied}</Notice>;
  return <Panel key={access.scope} access={access}/>;
}

function Panel({access}:{access:Context}) {
  const {view,problem,pending,notice,verify,refresh,check,command} = useOperations(access);
  if (problem) return <Notice type="warning" action={<Button onClick={()=>void refresh()}>{L.refresh}</Button>}>
    {problem}
  </Notice>;
  if (!view) return <Skeleton active/>;
  return <VStack gap={16}>
    {view.newer && <Notice>{D.opsNewerHint}</Notice>}
    <SectionTitle extra={<HStack>
      <Button size="small" disabled={!!pending} onClick={()=>void refresh()}>{verify ? L.verify : L.refresh}</Button>
      {view.hasChecks && access.execute && view.ready && <Button size="small" type="primary" disabled={!!pending || verify || view.state==="running"}
        loading={pending==="check"} onClick={()=>void check()}>{D.opsCheckNow}</Button>}
    </HStack>}>{D.opsStatusTitle}</SectionTitle>
    {view.version && <HStack><Tag>{view.version}</Tag><Sub>{access.stack.name}</Sub></HStack>}
    {notice && <Notice type="warning">{notice}</Notice>}
    {!view.verified && !view.hasChecks && <Notice type="warning">{L.unavailable}</Notice>}
    {!view.hasChecks ? <Notice action={view.link && <Link to={view.link}>{L.open}</Link>}>
      {L.empty}
    </Notice> : <>
      {view.stale && <Notice type="warning">{L.stale}</Notice>}
      {!view.ready && <Notice type="warning">{L.noTarget}</Notice>}
      {view.state==="running" && <Notice>{L.busy}</Notice>}
      {view.state==="unknown" && <Notice type="warning">{view.terminal ? L.mixed : L.uncertain}</Notice>}
      {!!view.rows.length && <DataTable inset noFoot columns={columns} data={view.rows}
        rowKey={r=>r.key} query={LOADED} empty={{title:L.missing}}/>}
    </>}
    {!!view.commands.length && <>
      <SectionTitle>{D.opsCommandsTitle}</SectionTitle>
      {!view.commandReady && <Sub>{L.notSingle}</Sub>}
      <HStack>
        {view.commands.map(cmd=><Button key={cmd.name}
          disabled={!access.execute || !cmd.approved || !!pending || !view.commandReady}
          title={cmd.approved ? undefined : D.opsNoScriptApproved}
          loading={pending==="command"} onClick={()=>void command(cmd.name)}>
          {D.opsRunCmd(cmd.name)}
        </Button>)}
      </HStack>
    </>}
  </VStack>;
}
