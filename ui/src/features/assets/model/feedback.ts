import { internalError } from "@/components/Notice/RequestError";
import { isApiError } from "@/lib/request/errors";
import { fields, type Field } from "./contract";
import L from "./messages.json";

export interface Issues {
  fields?: { name: Field; errors: string[] }[];
  top?: string;
  failure?: string;
  locked?: boolean;
  uncertain?: boolean;
}

function fieldText(name: Field, message: unknown) {
  const label = L.labels[name];
  for (const suffix of [L.required, L.string, L.zero]) {
    if (message === label + suffix) return label + suffix;
  }
  return message === L.duplicate ? L.duplicate : label + L.invalidField;
}

// Only local, known field names and messages can reach Ant Design.
export function issues(error: unknown, deleting: boolean): Issues {
  if (isApiError(error)) {
    if (error.status === 403 || error.status === 401) return { failure: L.denied, locked: true };
    if (error.status === 404) return { failure: L.missing, locked: true };
    if (error.status === 409) return { failure: deleting ? L.removeConflict : L.conflict, locked: deleting };
    if (error.status === 422 && error.code === "VALIDATION_FAILED" && !deleting) {
      const entries = error.details.fields;
      const errors = new Map<Field, Set<string>>();
      let top: string | undefined;
      for (const item of Array.isArray(entries) ? entries : []) {
        const name = fields.find(field => field === item?.field);
        if (!name) {
          if (item?.field === "id") top = L.path;
          else top ??= L.other;
          continue;
        }
        const messages = errors.get(name) ?? new Set<string>();
        messages.add(fieldText(name, item.message));
        errors.set(name, messages);
      }
      const mapped = fields.flatMap(name => {
        const list = errors.get(name);
        return list ? [{ name, errors: [...list] }] : [];
      });
      return { fields: mapped, top: top ?? (mapped.length ? undefined : L.other), locked: top === L.path };
    }
    if (error.status >= 400 && error.status < 500 && error.status !== 408) return { failure: L.rejected };
  }
  return { locked: true, uncertain: true, failure: internalError(error)?.text ?? L.uncertain };
}
