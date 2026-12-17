import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button, Input, Select, Flex } from "antd";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { appsKeys, readStackCommandJob } from "../../api";
import type { Context } from "../access";
import type { View } from "../model";
import S from "../messages.json";
import { projectJob, validJobId, validName, type Job } from "./model";
import L from "./messages.json";
import { CopyText, DescriptionList, Field, FormModal, Hint, Notice, SectionTitle, StatusDot, Time } from "@/foundation";

const D=msg.apps.stacks.detailPage;
type Props={
  access:Context; view:View; pending?:string; run:(name:string)=>void;
  job?:Job; error:string; lookup:(name:string,id:string)=>void;
};

export function CommandJobs({access,view,pending,run,job,error,lookup}:Props) {
  const [open,setOpen]=useState(false);
  const canQuery=access.canReadJobs && view.commandReady;
  return <Flex vertical gap={12}>
    <SectionTitle extra={canQuery &&
      <Button size="small" disabled={!!pending} onClick={()=>setOpen(true)}>{L.lookup}</Button>}>
      {D.opsCommandsTitle}
    </SectionTitle>
    {!view.commandReady && <Hint>{S.notSingle}</Hint>}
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
        <strong>{job.targetId ? L.accepted : L.title}</strong>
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
  const target=useRef(job.targetId);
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
      const parsed=projectJob(data,access,{...job,targetId:target.current});
      if (!parsed) throw new Error(L.invalidResult);
      target.current=parsed.targetId;
      return parsed;
    },
  });
  const result=read.data;
  const refresh=<Button size="small" disabled={read.isFetching} onClick={()=>void read.refetch()}>{L.refresh}</Button>;
  if (read.isFetching) return <Hint>{msg.common.loading}</Hint>;
  if (read.error || !result) return <Notice type="warning" action={refresh}>
    {read.error?.message===L.denied ? L.denied : read.error?.message===L.invalidResult ? L.invalidResult : L.unavailable}
  </Notice>;
  const tone=result.status==="success" ? "success" : result.status==="fail" ? "error" :
    result.status==="timeout" ? "warning" : result.status==="unknown" || result.status==="canceled" ? "neutral" : "processing";
  return <Flex vertical gap={12}>
    <DescriptionList items={[
      {label:S.host,value:job.host},
      {label:L.channel,value:L[result.channel]},
      {label:S.state,value:<StatusDot tone={tone}>{L.statuses[result.status]}</StatusDot>},
      {label:L.finished,value:result.finishedAt ? <Time value={result.finishedAt}/> : msg.common.empty},
      {label:L.exit,value:msg.common.empty},
      {label:L.output,value:<Hint>{L.noOutput}</Hint>,span:"all"},
    ]}/>
    <Flex gap={8} wrap align="center" justify="flex-end">{refresh}</Flex>
  </Flex>;
}
