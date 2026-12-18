import { msg } from "@/i18n";
import { formatActorName } from "@/lib/format";

const T = msg.audit;
const HEX_ID = /^[0-9a-f]{16,}$/i;
const UUID_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function own(map: Record<string, string>, key: string): string | undefined {
  return Object.hasOwn(map, key) ? map[key] : undefined;
}

export function isLongAuditId(value?: string): boolean {
  return !!value && (HEX_ID.test(value) || UUID_ID.test(value));
}

export function formatAuditAction(action?: string): string {
  if (!action) return msg.common.empty;
  const exact = own(T.actions, action);
  if (exact) return exact;
  const parts = action.split(".").filter(Boolean);
  if (parts.length < 2) return own(T.actionVerbs, action) ?? own(T.actionSegments, action) ?? action;
  const last = parts[parts.length - 1];
  const verb = own(T.actionVerbs, last);
  const subjects = (verb ? parts.slice(0, -1) : parts)
    .map((p) => own(T.actionSegments, p))
    .filter((v): v is string => !!v);
  if (subjects.length && verb) return `${subjects.join(" / ")} · ${verb}`;
  if (subjects.length) return subjects.join(" / ");
  if (verb) return verb;
  return action;
}

export function formatAuditActor(actorName?: string, actorId?: string): string {
  const raw = formatActorName(actorName) || formatActorName(actorId);
  if (!raw) return msg.common.empty;
  if (raw === "initial-admin") return T.initialAdmin;
  if (isLongAuditId(raw)) return `${raw.slice(0, 8)}…`;
  return raw;
}

export function formatAuditResourceType(resourceType?: string): string {
  if (!resourceType) return "";
  const exact = own(T.resourceTypes, resourceType);
  if (exact) return exact;
  const parts = resourceType.split(".").filter(Boolean);
  const mapped = parts.map((p) => own(T.actionSegments, p)).filter((v): v is string => !!v);
  return mapped.length === parts.length ? mapped.join(" / ") : resourceType;
}

function formatAuditResourceId(resourceType: string | undefined, resourceId: string): string {
  if (resourceId === "initial-admin") return T.initialAdmin;
  if (isLongAuditId(resourceId)) return `${resourceId.slice(0, 8)}…`;
  if (resourceType === "environment" || resourceType === "env") {
    const m = /^(.+?)\s*\/\s*([a-z_]+)$/i.exec(resourceId);
    if (m) {
      const roleLabel = own(msg.shell.envRole, m[2]!.toLowerCase());
      if (roleLabel) return `${m[1]} / ${roleLabel}`;
    }
  }
  return resourceId;
}

export function formatAuditObject(resourceType?: string, resourceId?: string): { text: string; title: string } {
  const title = [resourceType, resourceId].filter(Boolean).join(" / ");
  if (!title) return { text: msg.common.empty, title: "" };
  const typeLabel = formatAuditResourceType(resourceType);
  const idLabel = resourceId ? formatAuditResourceId(resourceType, resourceId) : "";
  return { text: [typeLabel, idLabel].filter(Boolean).join(" · "), title };
}
