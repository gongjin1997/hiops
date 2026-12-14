import { useMemo, useState } from "react";
import { Button } from "antd";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { stepLabel } from "../stepInputs";
import { msg } from "@/i18n";
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from "../api";
import s from "../apps.module.css";
import L from "./messages.json";
import { previewCommon, type PreviewRow } from "./plan";

type Props = {
  steps: TemplateStep[]; index: number; registry?: StepTypeDescriptor[]; params: TemplateParam[];
  apply?: (next: TemplateStep[]) => void;
};

function Child({ row, index, preview }: { row: PreviewRow; index: number; preview: boolean }) {
  const { step, name, type, issues, warning } = row;
  const S = msg.apps.editor.steps;
  return (
    <div className={s.box}>
      <HStack align="start" nowrap gap={12}>
        <span className={s.stepIdx}>{index + 1}</span>
        <VStack gap={4} className={s.stepText}>
          <HStack gap={4}>
            <strong>{name || L.unknown}</strong>
            {type && <Tag>{type}</Tag>}
            {step?.disable && <Tag>{L.disabled}</Tag>}
          </HStack>
          {step && preview && <Sub>{S.key} · {step.key} · {L.incoming} · {step.dependsOn?.join(", ") || L.sequential}</Sub>}
          {!!row.fields?.length && !issues.length && step?.type !== "sleepStep" &&
            <Sub>{L.inputs} · {row.fields.map(stepLabel).join(msg.common.listSep)}</Sub>}
          {step?.type === "sleepStep" && !issues.length &&
            <Sub>{String(step.config?.seconds ?? 0)} {L.seconds} {String(step.config?.millis ?? 0)} {L.millis}</Sub>}
          {step?.policy && <HStack>
            {step.policy.timeoutSeconds && <Sub>{S.timeout} · {step.policy.timeoutSeconds}</Sub>}
            {step.policy.retryCount !== undefined && <Sub>{S.retryCount} · {step.policy.retryCount}</Sub>}
            {step.policy.onFailure && <Sub>{step.policy.onFailure === "continue" ? S.onFailureContinue : S.onFailureFail}</Sub>}
          </HStack>}
          {step?.sourceComponent && <Sub>{msg.apps.components.origin(step.sourceComponent.name, step.sourceComponent.revision)}</Sub>}
          {!preview && row.originalKey && <Sub>{S.key} · {row.originalKey}</Sub>}
          {!preview && !!row.originalDeps?.length && <Sub>{L.incoming} · {row.originalDeps.join(msg.common.listSep)}</Sub>}
          {issues.map(issue => <div key={issue} className={s.invalid}>{L.child} {index + 1} · {issue}</div>)}
          {warning && <div className={s.stepWarn}>{warning}</div>}
        </VStack>
      </HStack>
    </div>
  );
}

export function CommonPanel({ steps, index, registry, params, apply }: Props) {
  const step = steps[index];
  const plan = useMemo(() => previewCommon(steps, index, registry, params), [steps, index, registry, params]);
  const [opened, setOpened] = useState<typeof plan>();
  const rows = (preview: boolean) => <>
    {plan.problems.map(reason => <Notice key={reason} type="warning">{reason}</Notice>)}
    {plan.rows.map((row, i) => <Child key={i} row={row} index={i} preview={preview} />)}
  </>;

  return (
    <div className={s.stepPanel}>
      <SectionTitle extra={apply && <Button onClick={() => setOpened(plan)}>{L.preview}</Button>}>
        {step.name || L.title}
      </SectionTitle>
      <Notice type="warning" title={L.retired}>{L.privacy}</Notice>
      <Sub>{msg.apps.editor.steps.key} · {step.key || "step-" + (index + 1)} · {L.incoming} · {step.dependsOn?.join(", ") || L.sequential}</Sub>
      <SectionTitle>{L.original}</SectionTitle>
      {rows(false)}
      {apply && opened === plan && <FormDrawer open title={L.previewTitle} readOnly={!plan.next}
        onClose={() => setOpened(undefined)} submitText={L.accept}
        onSubmit={() => { if (plan.next && opened === plan) apply(plan.next); }}>
        <VStack gap={12}>
          {plan.next ? <Notice>{L.noWrites}{L.copyHelp}</Notice> : <Notice type="error">{L.blocked}</Notice>}
          {rows(true)}
          {!!plan.affected.length && <Notice>{plan.affected.join(", ")} · {L.downstream} {plan.last}</Notice>}
        </VStack>
      </FormDrawer>}
    </div>
  );
}
