import { useLayoutEffect, useRef, useState } from "react";
import { Button, Input, Select } from "antd";
import { Field, Grid, HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";
import { numeric, type Draft } from "../model";
import type { Access } from "./access";
import { argumentsFor, catalog, compatible, encode, problem, sensitive, valueError, type Argument, type Script } from "./model";
import L from "./messages.json";

type Config = Draft["config"];
type Props = { config:Config; access?:Access; locked:boolean; stale:boolean; update:(next:Config)=>void };
type State = { scripts:Script[]; excluded:boolean; failed?:boolean };
const locator = (c:Config) => c.scriptId ? L.id : c.scriptName ? L.name : L.digest;

export function ScriptFields({config:c, access, locked, stale, update}:Props) {
  const [state,setState] = useState<State | "loading">();
  const [opened,setOpened] = useState<{ session:object; config:Config }>();
  const request = useRef<AbortController | undefined>(undefined);
  const enabled = !locked && access;
  const session = enabled ? enabled.session : undefined;
  useLayoutEffect(()=>()=>{ request.current?.abort(); },[session,c]);
  const close = () => {
    request.current?.abort();
    setState(undefined);
    setOpened(undefined);
  };
  const open = async () => {
    if (!enabled || !enabled.valid()) return;
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    const {signal} = controller;
    setOpened({session:enabled.session,config:c});
    setState("loading");
    try {
      const result = await api.get<{items:unknown[]}>(envApi(enabled.env,"/ops/scripts"), {
        signal,expectedStatus:200,get skipAuthRedirect(){return signal.aborted || !enabled.valid();},
      });
      if (signal.aborted) return;
      if (!enabled.valid() || !Array.isArray(result?.items)) throw new Error(L.failed);
      const scripts = catalog(result.items,enabled.env,enabled.app);
      setState({scripts,excluded:scripts.length < result.items.length});
    } catch {
      if (!signal.aborted) setState({scripts:[],excluded:false,failed:true});
    }
  };
  const binding = String(c.scriptId || c.scriptName || c.scriptDigest || "");
  return <VStack gap={8}>
    <HStack>
      {enabled && <Button onClick={()=>void open()}>{L.title}</Button>}
      {binding && <Sub>{locator(c)} · {binding}</Sub>}
      {binding && <Sub>{L.count} {Object.keys(c.scriptArgs ?? {}).length} · {L.exit} {String(c.expectExitCode ?? 0)}</Sub>}
    </HStack>
    {stale ? <Notice type="warning">{L.stale}</Notice> : !locked && !access ? <Sub>{L.denied}</Sub> :
      problem(c) ? <Sub>{problem(c)}</Sub> : !c.scriptId && <Sub>{L.legacy}</Sub>}
    {enabled && opened?.session === session && opened?.config === c && state && (state === "loading" || !state.scripts.length ?
      <FormDrawer open readOnly title={L.title} onClose={close} onSubmit={close}>
        {state === "loading" ? <Sub>{msg.common.loading}</Sub> :
          <Notice type="warning">{state.failed ? L.failed : state.excluded ? L.empty + L.skipped : L.empty}</Notice>}
      </FormDrawer> :
      <Editor config={c} list={state} close={close} apply={next=>{
        if (request.current && !request.current.signal.aborted && enabled.valid()) { update(next); close(); }
      }}/>)}
  </VStack>;
}

function Editor({config:c,list,close,apply}:{
  config:Config; list:State; close:()=>void; apply:(next:Config)=>void;
}) {
  const confirm = useConfirm();
  const initial = list.scripts.find(s=>compatible(c,s));
  const [script,setScript] = useState(initial);
  const [rows,setRows] = useState<Argument[]>(()=>initial ? argumentsFor(c,initial) : []);
  const [code,setCode] = useState(()=>String(c.expectExitCode ?? 0));
  const [refused,setRefused] = useState<string>();
  const live = useRef(false);
  useLayoutEffect(()=>{ live.current=true; return ()=>{live.current=false;}; },[]);
  const exit = numeric(code);
  const exitError = problem({scriptId:true,expectExitCode:exit});
  const next = script && encode(c,script,rows,exit);
  const choose = (id:string) => {
    const selected = list.scripts.find(s=>s.id===id);
    if (!selected || selected===script) return;
    setScript(selected);
    setRefused(undefined);
    setRows(argumentsFor(c,selected));
  };
  const submit = async () => {
    if (!script || !next || refused) return;
    if (script !== initial && (c.scriptId || c.scriptName || c.scriptDigest || c.scriptArgs || c.executeUser) &&
      !await confirm({title:L.replace,content:L.notice,okText:L.ok,warning:true})) return;
    if (live.current) apply(next);
  };
  const change = (key:string,value:string) => {
    if (sensitive(value)) { setRefused(key); return; }
    if (refused === key) setRefused(undefined);
    setRows(prev=>prev.map(a=>a.key===key ? {key,value} : a));
  };
  return <FormDrawer open title={L.title} onClose={close} onSubmit={()=>void submit()} submitText={L.apply}
    readOnly={!next || !!refused} cancelText={msg.common.cancel}>
    <VStack gap={16}>
      {!!c.scriptId && !initial && <Notice type="warning">{L.unavailable}</Notice>}
      {!c.scriptId && !!(c.scriptName || c.scriptDigest) && <Notice>{L.legacy}</Notice>}
      <Field label={L.select} required>
        <Select aria-label={L.select} showSearch={{optionFilterProp:"label"}} value={script?.id}
          options={list.scripts.map(s=>({value:s.id,label:s.name+" · "+s.id}))} onChange={choose}/>
      </Field>
      {list.excluded && <Sub>{L.skipped}</Sub>}
      {script && <>
        <Grid cols={2}>
          <Field label={L.kind}>{script.kind}</Field>
          <Field label={L.user}>{script.user || L.unbound}</Field>
        </Grid>
        <Field label={L.hash}><Sub>{script.digest}</Sub></Field>
        <Sub>{L.policy}</Sub>
        <Field label={L.exit} required error={exitError}>
          <Input aria-label={L.exit} inputMode="numeric" value={code} onChange={e=>setCode(e.target.value)}/>
        </Field>
        <Sub>{rows.length ? L.hint : L.none}</Sub>
        {rows.map(({key,value})=><VStack key={key} gap={4}>
          <Field label={key} error={refused===key ? L.sensitive : value===undefined ? undefined : valueError(value)}>
            <Input.TextArea aria-label={L.arg+" "+key} autoComplete="off" value={value ?? ""} autoSize={{minRows:1,maxRows:6}}
              onChange={e=>change(key,e.target.value)}/>
          </Field>
          {value === undefined || refused === key ? <Button size="small" aria-label={L.blank+" "+key}
            onClick={()=>change(key,"")}>{L.blank}</Button> : value==="" && <Sub>{L.emptyValue}</Sub>}
        </VStack>)}
        {rows.some(a=>a.value===undefined) && <Sub>{L.missing}</Sub>}
      </>}
    </VStack>
  </FormDrawer>;
}
