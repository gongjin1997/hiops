import { useLayoutEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { App } from "antd";
import { useConfirm } from "@/components/Overlay/Confirm";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { productionConfirmMeta } from "@/lib/env";
import { isApiError } from "@/lib/request/errors";
import { appsKeys, readStackOps, runStackOpsCommand, triggerStackOpsStatusCheck } from "../api";
import type { Context } from "./access";
import { older, project, receipt, type Sequence, type View } from "./model";
import L from "./messages.json";

const D = msg.apps.stacks.detailPage;
type Action = "command" | "check" | "read";
const denied = (e:unknown)=>isApiError(e) && [401,403,404].includes(e.status);

export function useOperations(access:Context) {
  const {env,id,scope,app,current,execute,environment} = access;
  const client = useQueryClient();
  const confirm = useConfirm();
  const {message} = App.useApp();
  const prod = productionConfirmMeta(environment,env);
  const key = [...appsKeys.stackOps(env,id),app,scope];
  const latest = useRef<Sequence | undefined>(undefined);
  const query = useQuery({
    queryKey:key, retry:false, gcTime:0, staleTime:0, refetchOnMount:"always",
    refetchOnWindowFocus:false, refetchOnReconnect:false,
    queryFn:async({signal})=>{
      const data = await readStackOps(env,id,signal);
      if (signal.aborted) throw new Error(L.denied);
      const view = project(data,access);
      if (!view) throw new Error(L.unavailable);
      if (older(view,latest.current)) throw new Error(L.changed);
      latest.current=view;
      return view;
    },
  });
  const [pending,setPending] = useState<Action>();
  const [notice,setNotice] = useState("");
  const [forbidden,setForbidden] = useState(false);
  const [verify,setVerify] = useState(false);
  const intent = useRef<AbortController | undefined>(undefined);
  const mounted = useRef(false);
  useLayoutEffect(()=>{
    mounted.current=true;
    return ()=>{ mounted.current=false; intent.current?.abort(); };
  },[]);
  const view = query.data;
  const canStart = () => {
    const cached = client.getQueryState<View>(key);
    return mounted.current && current() && !intent.current && !forbidden && cached?.fetchStatus==="idle" &&
      !!view && cached.data===view && !cached.error && execute;
  };
  const refresh = async () => {
    if (!mounted.current || !current() || intent.current || query.isFetching) return;
    const result = await query.refetch();
    if (!mounted.current || !current() || result.error) return;
    setVerify(false);
    setForbidden(false);
    setNotice("");
  };
  const perform = async (action:"command"|"check", name?:string) => {
    if (!canStart() || !view || (action==="check" && (verify || view.state==="running" || !view.ready))) return;
    if (name || prod.isProd) {
      const ok = await confirm({title:name ? D.opsCmdConfirm(name) : L.confirm,
        okText:name ? D.opsRunCmd(name) : D.opsCheckNow,...prod.confirmProps});
      if (!ok || !canStart()) return;
    }
    const token = new AbortController();
    intent.current=token;
    const active = ()=>mounted.current && intent.current===token && !token.signal.aborted && current();
    setPending(action);
    setNotice("");
    try {
      if (name) {
        await runStackOpsCommand(env,id,name,{confirmEnvironment:prod.confirmEnvironment});
        if (active()) void message.success(D.opsCmdSubmitted(name));
        return;
      }
      let result = "";
      try {
        const response = await triggerStackOpsStatusCheck(env,id,{
          expectedBinding:view.binding,expectedCheckSequence:view.sequence,confirmEnvironment:prod.confirmEnvironment,
        },token.signal);
        if (!active()) return;
        const stamp=receipt(response,access,view);
        if (stamp) latest.current=stamp;
        else result=L.ambiguous;
      } catch (cause) {
        if (denied(cause)) throw cause;
        result = isApiError(cause) && cause.status===409 ? L.changed :
          isApiError(cause) && [400,422].includes(cause.status) ? L.rejected : L.ambiguous;
      }
      if (!active()) return;
      // POST 只表明本次请求的受理情况。始终用同一堆栈的 GET 读取最新结果。
      setPending("read");
      setNotice(result || L.updating);
      const fresh = await query.refetch();
      if (!active()) return;
      setVerify(!!fresh.error || result===L.ambiguous);
      setNotice(result);
    } catch (cause) {
      if (!active()) return;
      if (denied(cause)) {
        setForbidden(true);
        void client.invalidateQueries({queryKey:authKeys.navigation(env)});
      } else setNotice(L.commandFailed);
    } finally {
      if (intent.current===token) {
        intent.current=undefined;
        if (mounted.current) setPending(undefined);
      }
    }
  };
  const problem = forbidden ? L.denied : query.error ? denied(query.error) ? L.denied :
    query.error.message===L.unavailable ? L.unavailable : query.error.message===L.changed ? L.changed : L.readError : undefined;
  return {view:query.isFetching && !pending ? undefined : view, problem,pending,notice,verify,refresh,
    check:()=>view?.ready && view.hasChecks && perform("check"),
    command:(name:string)=>view?.commandReady && view.commands.some(c=>c.name===name && c.approved) && perform("command",name)};
}
