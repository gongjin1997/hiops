import { useLayoutEffect, useRef } from "react";
import { Input, Select, Row, Col } from "antd";
import { Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { errors, known, numeric, replaceable, switchType, type Draft } from "./model";
import L from "./messages.json";
import { HttpFields } from "./http/HttpFields";
import { ScriptFields } from "./script/ScriptFields";
import { scriptSession, type Access } from "./script/access";
import S from "./script/messages.json";
import H from "./http/messages.json";
import { Field, FormGroup, Hint, IconButton, Notice, useConfirm } from "@/foundation";

const E = msg.apps.editor.ops;
const types = Object.entries(E.checkTypes).map(([value,label]) => ({ value,label }));
const text = (v: unknown) => typeof v === "string" || typeof v === "number" ? String(v) : "";

// 一个状态检查项是一组可增删的字段（FormGroup，D46）：标题行右边是删除；类型改不了的（含扩展字段）不能删
export function CheckRow({ index, row, rows, locked, fresh, access, change, remove }: {
  index: number; row: Draft; rows: Draft[]; access?:Access; locked: boolean;
  /** 刚添加、还没改过的检查项：先不显示校验提示（没输入前不报错） */
  fresh?: boolean;
  change: (next: Draft) => void; remove: () => void;
}) {
  const confirm = useConfirm();
  const current = useRef<Draft | undefined>(undefined);
  useLayoutEffect(() => {
    current.current = locked ? undefined : row;
    return () => { current.current = undefined; };
  }, [row, locked]);
  const title = E.checkTitle(index + 1, typeof row.name === "string" ? row.name.trim() : "");
  if (!known(row)) return <FormGroup title={title}>
    <Notice type="warning">{row.checkType === "http" ? H.blocked : row.checkType === "script" ? S.protected : L.unknown}</Notice>
  </FormGroup>;
  const canSwitch = replaceable(row);
  const issue = fresh ? {} as ReturnType<typeof errors> : errors(row,rows);
  const config = row.config;
  const patch = (key: string, value: string | number) => change({ ...row,config:{ ...config,[key]:value } });
  const choose = async (next: string) => {
    if (locked || !canSwitch || next === row.checkType) return;
    const ok = await confirm({ title:L.replace, content:L.notice, okText:L.ok, warning:true });
    if (ok && current.current === row) change(switchType(row,next));
  };
  return <FormGroup title={title}
    extra={!locked && canSwitch && <IconButton danger label={L.remove} icon={<Trash2 size={16}/>} onClick={remove}/>}>
    <Row gutter={[24, 16]}>
      <Col xs={24} lg={8}><Field label={E.checkName} required error={issue.name}>
        <Input aria-label={E.checkName} disabled={locked} value={row.name} onChange={e=>change({...row,name:e.target.value})} />
      </Field></Col>
      <Col xs={24} lg={8}><Field label={E.checkType} required>
        <Select aria-label={E.checkType} disabled={locked || !canSwitch}
          options={types} value={row.checkType} onChange={v=>void choose(v)} />
      </Field></Col>
      <Col xs={24} lg={8}><Field label={E.timeout} required error={issue.timeout}>
        <Input aria-label={E.checksTitle+" "+E.timeout} inputMode="numeric" disabled={locked} value={text(row.timeoutSeconds)}
          onChange={e=>change({...row,timeoutSeconds:numeric(e.target.value)})} />
      </Field></Col>
    </Row>
    {!canSwitch && <Hint>{L.extra}</Hint>}
    {row.checkType === "tcp" ? <Row gutter={[24, 16]}>
      <Col xs={24} lg={12}><Field label={L.host} required error={issue.host}>
        <Input aria-label={L.host} disabled={locked} value={text(config.host)} onChange={e=>patch("host",e.target.value)} />
      </Field></Col>
      <Col xs={24} lg={12}><Field label={L.port} required error={issue.port}>
        <Input aria-label={L.port} inputMode="numeric" disabled={locked} value={text(config.port)}
          onChange={e=>patch("port",numeric(e.target.value))} />
      </Field></Col>
    </Row> : row.checkType === "process" ? <>
      <Row gutter={[24, 16]}>
        <Col xs={24} lg={8}><Field label={L.process}>
          <Input aria-label={L.process} disabled={locked} value={text(config.processName)}
            onChange={e=>patch("processName",e.target.value)} />
        </Field></Col>
        <Col xs={24} lg={8}><Field label={L.pattern}>
          <Input aria-label={L.pattern} disabled={locked} value={text(config.processPattern)}
            onChange={e=>patch("processPattern",e.target.value)} />
        </Field></Col>
        <Col xs={24} lg={8}><Field label={L.instances} required error={issue.instances}>
          <Input aria-label={L.instances} inputMode="numeric" disabled={locked} value={text(config.minInstances)}
            onChange={e=>patch("minInstances",numeric(e.target.value))} />
        </Field></Col>
      </Row>
      {issue.process ? <Notice type="error">{issue.process}</Notice> : <Hint>{L.either}</Hint>}
    </> : row.checkType === "http" ?
      <HttpFields config={config} locked={locked} quiet={fresh} update={next=>change({...row,config:next})} /> :
      <ScriptFields config={config} access={access} locked={locked}
        stale={!!row[scriptSession] && row[scriptSession] !== access?.session}
        update={next=>{ if (access?.valid()) change({...row,config:next,[scriptSession]:access.session}); }}/>}
  </FormGroup>;
}
