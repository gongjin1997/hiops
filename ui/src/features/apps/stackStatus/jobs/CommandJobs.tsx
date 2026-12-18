import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button, Input, Select, Flex } from "antd";
import { ChevronDown, ChevronRight } from "lucide-react";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { appsKeys, readStackCommandJob } from "../../api";
import type { Context } from "../access";
import type { View } from "../model";
import S from "../messages.json";
import { projectJob, validJobId, validName, type Job, type Status, type TargetResult } from "./model";
import L from "./messages.json";
import { CopyText, DataTable, DescriptionList, Field, FormModal, Hint, IconButton, LOADED, Mono, Notice, SectionTitle, StatusDot, Time, type Column, type DataTableProps } from "@/foundation";

const D=msg.apps.stacks.detailPage;
type Props={
  access:Context; view:View; pending?:string; run:(name:string)=>void;
  job?:Job; error:string; lookup:(name:string,id:string)=>void;
};

const statusTone = (status:Status) =>
  status==="success" ? "success" : status==="fail" ? "error" :
    status==="timeout" ? "warning" : status==="unknown" || status==="canceled" ? "neutral" : "processing";

const targetIdentity = (r: TargetResult) => `${r.hostName} · ${r.memberId}`;

const targetColumns: Column<TargetResult>[] = [
  {
    key: "host",
    title: L.hostMember,
    width: 232,
    ellipsis: true,
    render: (_, r) => (
      <span title={`${r.hostName} (${r.memberId})`}>
        <span>{r.hostName}</span>{" "}<Hint>{r.memberId}</Hint>
      </span>
    ),
  },
  {
    key: "state",
    title: S.state,
    width: 92,
    render: (_, r) => <StatusDot tone={statusTone(r.status)}>{L.statuses[r.status]}</StatusDot>,
  },
  {
    key: "exit",
    title: L.exit,
    width: 72,
    align: "right",
    render: (_, r) => (r.exitCode !== undefined ? <Mono>{r.exitCode}</Mono> : msg.common.empty),
  },
  {
    key: "diagnostic",
    title: L.diagnostic,
    ellipsis: true,
    render: (_, r) => (r.diagnostic ? <span title={r.diagnostic}>{r.diagnostic}</span> : msg.common.empty),
  },
];

const targetExpansion: DataTableProps<TargetResult>["expandable"] = {
  columnWidth: 48,
  expandIcon: ({ expanded, record, onExpand }) => (
    <IconButton
      size="small"
      label={`${expanded ? L.hideTarget : L.showTarget} · ${targetIdentity(record)}`}
      aria-expanded={!!expanded}
      icon={expanded ? <ChevronDown size={16} aria-hidden /> : <ChevronRight size={16} aria-hidden />}
      onClick={(e) => onExpand(record, e)}
    />
  ),
  expandedRowRender: (r) => (
    <div role="group" aria-label={`${L.targetDetail} · ${targetIdentity(r)}`}>
      <DescriptionList
        columns={2}
        items={[
          { label: S.host, value: <Mono>{r.hostName}</Mono> },
          { label: S.member, value: <CopyText value={r.memberId} head={36} /> },
          { label: L.channel, value: L[r.channel] },
          { label: L.finished, value: r.finishedAt ? <Time value={r.finishedAt} /> : msg.common.empty },
          { label: S.state, value: <StatusDot tone={statusTone(r.status)}>{L.statuses[r.status]}</StatusDot> },
          { label: L.exit, value: r.exitCode !== undefined ? <Mono>{r.exitCode}</Mono> : msg.common.empty },
          { label: L.diagnostic, value: r.diagnostic || msg.common.empty, span: "all" },
        ]}
      />
    </div>
  ),
};

export function CommandJobs({access,view,pending,run,job,error,lookup}:Props) {
  const [open,setOpen]=useState(false);
  const canQuery=access.canReadJobs && view.commandReady;
  const acceptedReceipt=job ? (job.mode==="legacy" ? !!job.targetId : !!job.targetIds) : false;
  return <Flex vertical gap={12}>
    <SectionTitle extra={canQuery &&
      <Button size="small" disabled={!!pending} onClick={()=>setOpen(true)}>{L.lookup}</Button>}>
      {D.opsCommandsTitle}
    </SectionTitle>
    {!view.commandReady && <Hint>{view.commandUnavailableReason || S.notSingle}</Hint>}
    {view.commandReady && view.commandMode==="modern" && (
      <Hint>{L.targetScope.replace("{count}",String(view.commandTargets.length))
        .replace("{hosts}",view.commandTargets.map(t=>t.host).join(L.sep))}</Hint>
    )}
    <Flex gap={8} wrap align="center">
      {view.commands.map(cmd=><Button key={cmd.name}
        disabled={!access.execute || !cmd.approved || !cmd.id || !!pending || !view.commandReady || !validName(cmd.name)}
        title={cmd.approved ? undefined : D.opsNoScriptApproved}
        loading={pending==="command"} onClick={()=>run(cmd.name)}>
        {D.opsRunCmd(cmd.name)}
      </Button>)}
    </Flex>
    {error && <Notice type="warning">{error}</Notice>}
    {job && <Flex vertical gap={8}>
      <Flex gap={8} wrap align="center">
        <strong>{acceptedReceipt ? L.accepted : L.title}</strong>
        <span>{job.name}</span>
        <Hint>{L.job}</Hint><CopyText value={job.jobId} head={32}/>
      </Flex>
      {canQuery ? <Result key={JSON.stringify(job)} access={access} job={job}/> : <Hint>{L.access}</Hint>}
    </Flex>}
    {open && canQuery && !pending && <Lookup view={view} job={job} close={()=>setOpen(false)} lookup={lookup}/>}
  </Flex>;
}

function Lookup({view,job,close,lookup}:Pick<Props,"view"|"job"|"lookup"> & {close:()=>void}) {
  const [name,setName]=useState(job?.name ?? (view.commands.length===1 ? view.commands[0].name : ""));
  const [value,setValue]=useState("");
  const [submitted,setSubmitted]=useState(false);
  const valid=validName(name) && view.commands.some(cmd=>cmd.name===name);
  const submit=()=>{
    setSubmitted(true);
    if (!valid || !validJobId(value)) return;
    lookup(name,value);
    close();
  };
  return <FormModal open title={L.lookup} submitText={L.query} onSubmit={submit} onClose={close}>
    <Flex vertical gap={16}>
      <Field label={L.command} required error={submitted && !valid ? L.select : undefined}>
        <Select aria-label={L.command} value={name || undefined} onChange={setName}
          options={view.commands.map(c=>({value:c.name,label:c.name,disabled:!validName(c.name)}))}/>
      </Field>
      <Field label={L.job} required error={submitted && !validJobId(value) ? L.invalid : undefined}>
        <Input aria-label={L.job} autoComplete="off" value={value} onChange={e=>setValue(e.target.value)}/>
      </Field>
      <Hint>{L.hint}</Hint>
    </Flex>
  </FormModal>;
}

function Result({access,job}:{access:Context;job:Job}) {
  const {env,id,scope,current}=access;
  // 手动输入编号时以首次专读确证目标，后续刷新不能切换到其他目标。
  const legacyTarget=useRef(job.mode==="legacy" ? job.targetId : undefined);
  const modernTargets=useRef(job.mode==="modern" ? job.targetIds : undefined);
  const read=useQuery({
    queryKey:[...appsKeys.stackOps(env,id),"job",scope,job],
    gcTime:0,retry:false,staleTime:0,refetchOnMount:"always",refetchOnReconnect:false,refetchOnWindowFocus:false,
    queryFn:async({signal})=>{
      if (!access.canReadJobs || !current()) throw new Error(L.denied);
      let data:unknown;
      try {
        data=await readStackCommandJob(env,id,job.name,job.jobId,signal);
      } catch (cause) {
        throw new Error(isApiError(cause) && [401,403,404].includes(cause.status) ? L.denied : L.unavailable);
      }
      if (signal.aborted || !current()) throw new Error(L.denied);
      const pinned:Job=job.mode==="legacy"
        ? {...job,targetId:legacyTarget.current}
        : {...job,targetIds:modernTargets.current};
      const parsed=projectJob(data,access,pinned);
      if (!parsed) throw new Error(L.invalidResult);
      if (parsed.mode==="legacy") legacyTarget.current=parsed.targetId;
      else modernTargets.current=parsed.targetIds;
      return parsed;
    },
  });
  const result=read.data;
  const refresh=<Button size="small" disabled={read.isFetching} onClick={()=>void read.refetch()}>{L.refresh}</Button>;
  if (read.isFetching) return <Hint>{msg.common.loading}</Hint>;
  if (read.error || !result) return <Notice type="warning" action={refresh}>
    {read.error?.message===L.denied ? L.denied : read.error?.message===L.invalidResult ? L.invalidResult : L.unavailable}
  </Notice>;
  const tone=statusTone(result.status);
  if (result.mode==="legacy" && job.mode==="legacy") {
    return <Flex vertical gap={12}>
      <DescriptionList items={[
        {label:S.host,value:job.host},
        {label:L.channel,value:L[result.channel]},
        {label:S.state,value:<StatusDot tone={tone}>{L.statuses[result.status]}</StatusDot>},
        {label:L.finished,value:result.finishedAt ? <Time value={result.finishedAt}/> : msg.common.empty},
        {label:L.exit,value:result.exitCode!==undefined ? String(result.exitCode) : msg.common.empty},
        {label:L.output,value:<Hint>{L.noOutput}</Hint>,span:"all"},
      ]}/>
      <Flex gap={8} wrap align="center" justify="flex-end">{refresh}</Flex>
    </Flex>;
  }
  if (result.mode==="modern") {
    return <Flex vertical gap={12}>
      <DescriptionList columns={3} items={[
        {label:S.state,value:<StatusDot tone={tone}>{L.statuses[result.status]}</StatusDot>},
        {label:L.targetsTitle,value:L.targetCount.replace("{count}",String(result.targets.length))},
        {label:L.finished,value:result.finishedAt ? <Time value={result.finishedAt}/> : msg.common.empty},
        {label:L.output,value:<Hint>{L.noOutputModern}</Hint>,span:"all"},
      ]}/>
      <DataTable variant="inset" noFoot columns={targetColumns} expandable={targetExpansion} data={result.targets}
        rowKey={r=>r.memberId} query={LOADED} empty={{title:S.missing}}/>
      <Flex gap={8} wrap align="center" justify="flex-end">{refresh}</Flex>
    </Flex>;
  }
  return null;
}
