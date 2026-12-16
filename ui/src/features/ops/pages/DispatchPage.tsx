// 文件分发（DESIGN.md 7.10，P5）：向在线主机下发文本或配置文件，经统一执行内核推进并跳至执行详情。
// 两栏（D25）：左边填写，右边摘要栏写将要写到哪里、权限和属主、内容大小、目标主机在线情况。
import { useRef, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Input, Select } from "antd";
import { FolderOpen, Upload } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono } from "@/components/Display/Display";
import { HostPicker, TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Grid, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useMe } from "@/lib/auth";
import { AsideSection, FormColumns } from "@/components/Overlay/Forms";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { FilePicker, FileSummary } from "../repositoryDispatch/FilePicker";
import { useRepositoryScope } from "../repositoryDispatch/repository";
import { useRepository } from "../repositoryDispatch/useRepository";
import L from "../repositoryDispatch/messages.json";
import { formatNumber } from "@/lib/format";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAccountJob } from "../JobAccount";
import { dispatchOpsFile } from "../api";
import { isValidAbsolutePath, parseOctalMode } from "../util";
import s from "../ops.module.css";

const D = msg.ops.dispatch;

export function DispatchPage() {
  const env = useRequiredEnvId();
  const user = useMe().data?.user.id;
  const scope = useRepositoryScope(env);
  return <ConfirmProvider key={JSON.stringify([user, env, scope])}>
    <DispatchForm env={env} scope={scope} />
  </ConfirmProvider>;
}

function DispatchForm({ env, scope }: { env: string; scope?: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const { message } = AntdApp.useApp();
  const fileRef = useRef<HTMLInputElement>(null);

  const [name, setName] = useState("");
  const [hosts, setHosts] = useState<string[]>([]);
  const [path, setPath] = useState("");
  const [group, setGroup] = useState("");
  const [mode, setMode] = useState("0644");
  const [content, setContent] = useState("");

  const repo = useRepository(env, scope);
  const { file, issues, clear } = repo;
  const hidden = issues.source === L.denied;
  const [reading, setReading] = useState(false);
  const job = useAccountJob(env, {
    dirty: !!name || !!hosts.length || !!path || !!group || mode !== "0644" || !!content || !!file,
    success: D.submitted,
    send: (executeUser, confirmEnvironment) => {
      const target = { name: name.trim() || undefined, hosts, path: path.trim(), executeUser,
        group: group.trim() || undefined, mode: parseOctalMode(mode), confirmEnvironment };
      return file ? repo.send(target) : dispatchOpsFile(env, { ...target, content });
    },
  });

  const handleLoadFile = async (file: File | undefined) => {
    if (!file || reading || job.busy || repo.open) return;
    setReading(true);
    try {
      setContent(await file.text());
    } catch {
      void message.error(L.localFailed);
    } finally {
      if (fileRef.current) fileRef.current.value = "";
      setReading(false);
    }
  };

  const handleSubmit = async () => {
    if (reading || repo.open || issues.source || (file && !scope)) return;
    if (hosts.length === 0) {
      void message.error(D.needHosts);
      return;
    }
    if (!isValidAbsolutePath(path)) {
      void message.error(D.needPath);
      return;
    }
    await job.start({
      title: prod.isProd ? D.prodConfirmTitle(path.trim()) : D.confirmTitle(path.trim()),
      content: <VStack gap={8}>
        {file && <FileSummary file={file} />}
        <Descriptions columns={1} items={[
          { label: D.owner, value: job.username || D.defaultAccount },
          { label: D.group, value: group.trim() || D.defaultGroup },
        ]} />
        {D.overwriteNote}
      </VStack>,
      okText: D.submit,
      warning: true,
      ...prod.confirmProps,
    }, prod.confirmEnvironment);
  };

  return (
    <Card fill>
      <CardHead title={D.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={D.asideRun}>
                <Descriptions
                  columns={2}
                  items={[
                    { label: D.path, value: path.trim() ? <Mono>{path.trim()}</Mono> : D.asideNoPath, span: "all" },
                    { label: D.mode, value: <Mono>{mode}</Mono> },
                    { label: D.owner, value: job.username || D.defaultAccount },
                    { label: D.group, value: group.trim() || D.defaultGroup },
                    ...(file && !hidden ? [{ label: L.source, value: file.name, span: "all" as const }] : []),
                    ...(!hidden ? [{ label: D.size, value: file ? formatNumber(file.sizeBytes) + " " + L.bytes :
                      content ? D.sizeValue(content.split("\n").length, new Blob([content]).size) : D.emptyContent }] : []),
                  ]}
                />
                <span className={s.muted}>{D.overwriteNote}</span>
              </AsideSection>
              <AsideSection title={D.hosts}>
                <TargetHostList env={env} value={hosts} valueKey="hostName" />
              </AsideSection>
            </>
          }
        >
          <VStack gap={16}>
            <Notice type="info">{D.intro}</Notice>

            <VStack gap={4}>
              <Label optional>{D.name}</Label>
              <Input aria-label={D.name} disabled={job.busy} value={name} onChange={e => setName(e.target.value)} />
            </VStack>

            <VStack gap={4}>
              <Label required>{D.hosts}</Label>
              <HostPicker env={env} disabled={job.busy} value={hosts} onChange={v => { setHosts(v); clear("hosts"); }} valueKey="hostName" requireAgent />
              {issues.hosts && <span role="alert" className={s.accountError}>{issues.hosts}</span>}
            </VStack>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label required>{D.path}</Label>
                <Input aria-label={D.path} disabled={job.busy} value={path} onChange={e => { setPath(e.target.value); clear("path"); }} placeholder="/etc/app/config.ini" />
                {issues.path && <span role="alert" className={s.accountError}>{issues.path}</span>}
                <span className={s.muted}>{D.pathHelp}</span>
              </VStack>
              <VStack gap={4}>
                <Label required>{D.mode}</Label>
                <Select
                  aria-label={D.mode} disabled={job.busy}
                  className={s.selectShort}
                  value={mode}
                  onChange={v => { setMode(v); clear("mode"); }}
                  options={["0644", "0600", "0755", "0750"].map((m) => ({ value: m, label: m }))}
                />
                {issues.mode && <span role="alert" className={s.accountError}>{issues.mode}</span>}
              </VStack>
            </Grid>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label optional>{D.account}</Label>
                {job.field}
                {issues.executeUser && !job.username && <span role="alert" className={s.accountError}>{issues.executeUser}</span>}
                <span className={s.muted}>{msg.ops.accountChoice.owner}</span>
              </VStack>
              <VStack gap={4}>
                <Label optional>{D.group}</Label>
                <Input aria-label={D.group} disabled={job.busy} value={group} onChange={e => { setGroup(e.target.value); clear("group"); }} />
                {issues.group && <span role="alert" className={s.accountError}>{issues.group}</span>}
              </VStack>
            </Grid>

            <VStack gap={8}>
              <HStack justify="between">
                <Label optional={!file}>{file ? L.source : D.content}</Label>
                <HStack>
                  {file ? <Button size="small" disabled={job.busy} onClick={() => repo.choose()}>{L.back}</Button> : <>
                    <input ref={fileRef} type="file" className={s.hiddenInput} onChange={e => void handleLoadFile(e.target.files?.[0])} />
                    <Button size="small" disabled={job.busy} loading={reading} icon={<Upload size={14} />}
                      onClick={() => fileRef.current?.click()}>{D.loadFile}</Button>
                  </>}
                  {scope && <Button size="small" disabled={job.busy || reading} icon={<FolderOpen size={14} />}
                    onClick={() => repo.setOpen(true)}>{file ? L.replace : L.open}</Button>}
                </HStack>
              </HStack>
              {file ? <>
                {!hidden && <FileSummary file={file} />}
                {!hidden && content && <span className={s.muted}>{L.draft}</span>}
              </> : <Input.TextArea aria-label={D.content} disabled={job.busy || reading} rows={14} value={content}
                onChange={e => setContent(e.target.value)} className={s.mono} />}
              {(issues.source || issues.form) && <Notice type="error">{issues.source || issues.form}</Notice>}
              {repo.open && scope && <FilePicker env={env} scope={scope} apply={repo.choose}
                denied={repo.denied} close={() => repo.setOpen(false)} />}
            </VStack>
          </VStack>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" aria-label={D.submit} loading={job.busy} disabled={job.blocked || !!issues.source || reading || repo.open} onClick={() => void handleSubmit()}>
          {D.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
