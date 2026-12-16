import type { Context } from "../access";
import type { View } from "../model";
import L from "./messages.json";

type Fields = Record<string,unknown>;
type Source = Pick<Context,"env"|"app"|"id"|"stack">;
type Channel = "agent" | "salt";
export type Job = {
  jobId:string; name:string; commandId:string; host:string; memberId:string;
  templateId:string; version:string; channel:Channel; targetId?:string;
};
type Status = keyof typeof L.statuses;
export type JobResult = {status:Status;channel:Channel;finishedAt?:string;targetId:string};

const object = (v:unknown):v is Fields => !!v && typeof v==="object" && !Array.isArray(v);
const identifier = (v:unknown):v is string => typeof v==="string" && v!=="" && v.trim()===v && !/[\p{Cc}\p{Cs}]/u.test(v);
const same = (value:unknown,want:unknown) => value===undefined || value===want;
const channel = (v:unknown):v is Channel => v==="agent" || v==="salt";
export const validJobId = (v:unknown):v is string => typeof v==="string" && /^[a-f0-9]{32}$/.test(v);
export const validName = (name:string) => !!name && name===name.trim() && name!=="." && name!==".." &&
  !/[\p{Cc}\p{Cs}]/u.test(name) && [...name].length<=64;

export function identify(ctx:Source,view:View,name:string,id:unknown):Job | undefined {
  const member=view.commandTarget;
  const cmd=view.commands.find(c=>c.name===name);
  if (!view.commandReady || !member || !cmd || !identifier(cmd.id) || !validName(name) || !validJobId(id) ||
    ctx.id!==ctx.stack.id || !ctx.stack.templateId || ctx.stack.templateVersion!==view.version) return;
  return {jobId:id,name,commandId:cmd.id,host:member.host,memberId:member.key,
    templateId:ctx.stack.templateId,version:view.version,channel:member.channel};
}

function matches(v:Fields,ctx:Source,job:Job) {
  return same(v.environmentId,ctx.env) && same(v.envId,ctx.env) && same(v.project,ctx.env) && same(v.appId,ctx.app) &&
    same(v.stackId,ctx.id) && same(v.templateId,job.templateId) && same(v.templateVersion,job.version) &&
    same(v.commandId,job.commandId) && same(v.commandName,job.name) && same(v.jobId,job.jobId) &&
    same(v.hostName,job.host) && same(v.memberId,job.memberId);
}

// 仅保留可核对的作业标识，不能将传输回执当作执行结果或运行链接。
export function accepted(v:unknown,ctx:Source,view:View,name:string):Job | undefined {
  if (!object(v) || v.stackId!==ctx.id || v.commandName!==name || !object(v.receipt)) return;
  const job=identify(ctx,view,name,v.jobId);
  if (!job || !matches(v,ctx,job) || !matches(v.receipt,ctx,job) || v.receipt.channel!==job.channel ||
    v.receipt.status!=="queued" || v.receipt.jobId!==job.jobId || v.receipt.hostName!==job.host || !identifier(v.receipt.targetId)) return;
  return {...job,targetId:v.receipt.targetId};
}

export function stillBound(job:Job,ctx:Source,view:View) {
  const current=identify(ctx,view,job.name,job.jobId);
  return !!current && current.commandId===job.commandId && current.memberId===job.memberId &&
    current.channel===job.channel && current.host===job.host && current.templateId===job.templateId && current.version===job.version;
}

// 结果只能来自同一堆栈和命令下按作业号读取的公开投影，不解析原始日志或私有字段。
export function projectJob(v:unknown,ctx:Source,job:Job):JobResult | undefined {
  if (!object(v) || !matches(v,ctx,job) || v.stackId!==ctx.id || v.jobId!==job.jobId || v.commandName!==job.name ||
    v.templateId!==job.templateId || v.templateVersion!==job.version || v.hostName!==job.host ||
    v.commandId!==job.commandId || !identifier(v.targetId) || !same(job.targetId,v.targetId) ||
    !channel(v.channel) || v.channel!==job.channel || typeof v.status!=="string" ||
    !Object.hasOwn(L.statuses,v.status)) return;
  const status=v.status as Status;
  const {finishedAt}=v;
  if (finishedAt!==undefined && (typeof finishedAt!=="string" || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d/.test(finishedAt) ||
    finishedAt.startsWith("0001-") || !Number.isFinite(Date.parse(finishedAt)))) return;
  const terminal=status==="success" || status==="fail" || status==="canceled";
  if (terminal!==(finishedAt!==undefined)) return;
  // 原普通脚本没有可信的结构化退出码或标准输出。
  return {status,channel:v.channel,finishedAt,targetId:v.targetId};
}
