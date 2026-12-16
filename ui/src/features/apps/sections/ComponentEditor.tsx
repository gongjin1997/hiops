import { hostIssues } from "../hostOperations/validate";
import { hostError } from "../hostOperations/errors";
import { useEffect, useRef, useState } from "react";
import { Button, Input, Skeleton, Switch } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Field, Grid, HStack, Label, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, useCloseGuard, useUnsavedGuard, FormLock } from "@/components/Overlay/Forms";
import { ErrorState } from "@/components/States/States";
import { errorText, useAction } from "@/lib/query/action";
import { isApiError, type FieldError } from "@/lib/request/errors";
import { remainingIssues } from "../stepInputs";
import { apiSaveError } from "../apiStep/input";
import { useApiStep } from "../apiStep/useApiStep";
import { useConfigUpdates } from "../configUpdates";
import { appsKeys, saveComponent, useComponent, useStepTypes, type ComponentTemplate, type TemplateStep } from "../api";
import { StepOrchestrator } from "./StepOrchestrator";
import s from "../apps.module.css";

const C = msg.apps.components;
const T = msg.common;

export function ComponentDetails({ env, id, close }: { env: string; id: string; close: () => void }) {
  const detail = useComponent(env, id, true);
  const item = detail.data;
  const source = item?.legacySource;
  return (
    <FormDrawer title={item ? C.viewTitle(item.name) : T.detail} open size={720} readOnly onClose={close} onSubmit={close}>
      {detail.error ? <ErrorState error={detail.error} onRetry={() => void detail.refetch()} /> : !item ? <Skeleton active /> :
        <VStack>
          <Descriptions columns={2} items={[
            { label: C.code, value: <Mono>{item.code || T.empty}</Mono> },
            { label: C.state, value: [C.revision(item.revision), item.disabled ? T.disabled : T.enabled].join(T.titleSep) },
            { label: C.category, value: item.category || T.empty },
            { label: C.cols.steps, value: item.stepCount },
            { label: C.updatedBy, value: <Person name={item.updatedBy} /> },
            { label: C.cols.updatedAt, value: <Time value={item.updatedAt} /> },
            { label: C.description, value: item.description || T.empty, span: "all" },
          ]} />
          {item.disabledReason && <Notice type="warning">{item.disabledReason}</Notice>}
          {source && <details>
            <summary>{C.oldContent} {source.contentType}</summary>
            {source.redacted ? <Notice>{C.hidden}</Notice> : <pre className={s.source}>{source.content}</pre>}
          </details>}
          {!!item.steps.length && <div className={s.preview}>
            <StepOrchestrator env={env} steps={item.steps} onChange={() => undefined} readOnly allowInsertComponent={false} />
          </div>}
        </VStack>}
    </FormDrawer>
  );
}

type EditorProps = { env: string; id?: string; copy?: boolean; close: () => void };

export function ComponentEditor(props: EditorProps) {
  const query = useComponent(props.env, props.id ?? "");
  if (props.id && (query.error || !query.data || query.data.readOnly)) {
    return <Card fill>
      <CardHead title={C.editTitle} line />
      <CardBody scroll>
        {query.error ? <ErrorState error={query.error} onRetry={() => void query.refetch()} /> :
          query.data ? <Notice type="warning">{query.data.disabledReason || C.readOnly}</Notice> : <Skeleton active />}
      </CardBody>
      <CardFoot><Button onClick={props.close}>{T.back}</Button></CardFoot>
    </Card>;
  }
  return <EditForm {...props} initial={query.data} />;
}

function EditForm({ env, initial, copy, close }: EditorProps & { initial?: ComponentTemplate }) {
  // 修订和步骤取同一次读取的快照。查看新修订不会给旧草稿替换 revision。
  const [original] = useState(copy ? undefined : initial);
  const [name, setName] = useState(original?.name ?? "");
  const [code, setCode] = useState(original?.code ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [category, setCategory] = useState(initial?.category ?? "");
  const [disabled, setDisabled] = useState(initial?.disabled ?? false);
  const [steps, setSteps] = useState<TemplateStep[]>(initial?.steps ?? []);
  const registry = useStepTypes(env);
  const configState = useConfigUpdates(env, steps, JSON.stringify(["component", initial?.id, initial?.revision]), registry.isError ? undefined : registry.data);
  const apiState = useApiStep({ env, steps, registry: registry.isError ? undefined : registry.data,
    scope: JSON.stringify(["component", initial?.id, initial?.revision]), component: true, editing: true });
  const [localErrors, setLocalErrors] = useState<FieldError[]>([]);
  const [tried, setTried] = useState(false);
  const [latest, setLatest] = useState(false);
  const lock = useRef(false);
  const dirty = name !== (original?.name ?? "") || code !== (original?.code ?? "") ||
    category !== (initial?.category ?? "") || description !== (initial?.description ?? "") ||
    disabled !== !!initial?.disabled || (initial ? steps !== initial.steps : steps.length > 0);
  useUnsavedGuard(dirty);
  const cancel = useCloseGuard(dirty, close);
  const save = useAction(() => saveComponent(env, {
    name: name.trim(), code: code.trim(), category: category.trim(), description, disabled, steps,
  }, original).catch(err => { throw hostError(apiSaveError(err, steps), steps); }), {
    success: original ? C.saved : C.created, invalidate: [appsKeys.components(env)], errorToast: false, onSuccess: close,
  });
  const errors = isApiError(save.error) ? save.error.fieldErrors : localErrors;
  const field = (key: string) => errors.find(e => e.field === key)?.message;
  const conflict = !!field("revision");
  const submit = () => {
    if (lock.current || conflict) return;
    setTried(true);
    if (!name.trim() || !code.trim() || steps.length === 0) return;
    const issues = [...configState.validate([], true), ...apiState.validate([]),
      ...hostIssues(steps, [], registry.isError ? undefined : registry.data, [], true)];
    setLocalErrors(issues);
    if (issues.length) return;
    lock.current = true;
    save.mutate(undefined, { onError: apiState.rejected, onSettled: () => { lock.current = false; } });
  };
  const change = () => { if (save.isError && !conflict) save.reset(); };
  const nameError = tried && !name.trim() ? T.fieldRequired(C.name) : field("name");
  const codeError = tried && !code.trim() ? T.fieldRequired(C.code) : field("code");
  const issue = conflict ? C.conflict : save.error ? errorText(save.error) : tried && !steps.length ? C.needStep : "";
  const feedback = useRef<HTMLDivElement>(null);
  useEffect(() => { if (issue) feedback.current?.scrollIntoView?.({ block: "nearest" }); }, [issue]);

  return (
    <Card fill>
      <CardHead title={original ? C.editTitle : copy ? C.copyTitle : C.addTitle} line
        sub={original && C.revision(original.revision)}
        extra={dirty && <Sub>{T.unsavedChanges}</Sub>} />
      <CardBody scroll form>
        <FormLock locked={save.isPending}><VStack>
          {copy && <Notice>{C.copyHint}</Notice>}
          {original && !original.code && <Notice>{C.legacyHint}</Notice>}
          <Grid cols={3}>
            <Field label={C.name} required error={nameError}>
              <Input aria-label={C.name} value={name} maxLength={64} status={nameError ? "error" : undefined}
                onChange={e => { setName(e.target.value); change(); }} />
            </Field>
            <Field label={C.code} required error={codeError}>
              <Input className={s.code} aria-label={C.code} value={code} maxLength={64} status={codeError ? "error" : undefined}
                onChange={e => { setCode(e.target.value); change(); }} />
            </Field>
            <Field label={C.category} optional error={field("category")}>
              <Input aria-label={C.category} value={category} maxLength={64} onChange={e => { setCategory(e.target.value); change(); }} />
            </Field>
          </Grid>
          <Field label={C.description} optional error={field("description")}>
            <Input.TextArea rows={2} aria-label={C.description} maxLength={5000} value={description}
              onChange={e => { setDescription(e.target.value); change(); }} />
          </Field>
          <HStack>
            <Switch aria-label={T.disable} checked={disabled} onChange={value => { setDisabled(value); change(); }} />
            {T.disable}<Sub>{C.stateHint}</Sub>
          </HStack>
          <Label required>{C.steps}</Label>
          <div ref={feedback}>
            {issue && <Notice type="error" action={conflict && <Button size="small" onClick={() => setLatest(true)}>{C.latest}</Button>}>
              {issue}
            </Notice>}
          </div>
          {configState.warning && <Notice type="warning">{configState.warning}</Notice>}
          <StepOrchestrator env={env} steps={steps} configState={configState} apiState={apiState} errors={errors} allowInsertComponent={false}
            onChange={value => { setLocalErrors(remainingIssues(errors, steps, value)); setSteps(value); change(); }} />
        </VStack></FormLock>
      </CardBody>
      <CardFoot>
        <Button disabled={save.isPending} onClick={() => void cancel()}>{T.cancel}</Button>
        <Button type="primary" disabled={conflict || configState.unavailable || configState.busy || !!apiState.warning} loading={save.isPending} onClick={submit}>{C.save}</Button>
      </CardFoot>
      {original && latest && <ComponentDetails env={env} id={original.id} close={() => setLatest(false)} />}
    </Card>
  );
}
