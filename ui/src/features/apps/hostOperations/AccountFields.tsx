import { useRef, useState } from "react";
import { Button, Input, type InputRef } from "antd";
import { Field, HStack, Sub, VStack } from "@/components/Layout/Layout";
import type { StepInputField } from "../api";
import { changed, text, type Config } from "../stepInputs";
import { accountIssue, editPassword, writeId } from "./accounts";
import M from "./messages.json";

export function AccountField({ config, field, locked, type, update, error, component }: {
  config: Config; field: StepInputField; locked?: boolean; type: string; component: boolean;
  update: (config: Config) => void; error?: string;
}) {
  const input = useRef<InputRef>(null);
  const [revision, reset] = useState(0);
  const { key, required } = field;
  if (key === "password") {
    if (component) return <Sub>{M.noSecret}</Sub>;
    const pending = !!writeId(config);
    return <div data-field={key}>
      <Field label={M.password} required={required && !config.passwordSet} error={error}>
        <VStack gap={4}>
          {!!config.passwordSet && !field.unavailableReason && !pending && <Sub>{M.saved}</Sub>}
          {field.unavailableReason && <Sub>{field.unavailableReason}</Sub>}
          {!locked && <Input.Password key={revision} ref={input} visibilityToggle={false} aria-label={M.password} autoComplete="new-password"
            status={error ? "error" : undefined} onChange={e => update(editPassword(config, e.target.value))} />}
          {!locked && pending && <HStack><Sub>{M.draft}</Sub>
            <Button size="small" onClick={() => {
              if (input.current?.input) input.current.input.value = "";
              reset(n => n + 1);
              update(editPassword(config, ""));
            }}>{M.clear}</Button>
          </HStack>}
        </VStack>
      </Field>
    </div>;
  }
  const label = key === "gid" ? M.gid : key === "userName" ? M.userName :
    type === "addUser" || type === "updateUser" ? M.group : M.groupName;
  const problem = error || accountIssue(key, config[key], false);
  return <div data-field={key}>
    <Field label={label} required={required || (component && type === "updateUser" && key === "groupName")} error={problem}>
      <Input aria-label={label} disabled={locked} status={problem ? "error" : undefined} value={text(config[key])}
        onChange={e => update(changed(config, key, e.target.value))} />
      {type === "updateUser" && key === "groupName" && !component && <Sub>{M.change}</Sub>}
    </Field>
  </div>;
}
