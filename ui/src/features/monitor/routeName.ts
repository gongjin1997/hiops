import { msg } from "@/i18n";

const K = msg.monitor.metrics;

function own(map: Record<string, string>, key: string): string | undefined {
  return Object.hasOwn(map, key) ? map[key] : undefined;
}

export function formatMetricRoute(route: string): string {
  const trimmed = route.trim();
  const match = /^(GET|POST|PUT|PATCH|DELETE)\s+(\S+)$/i.exec(trimmed);
  const method = match ? match[1].toUpperCase() : "";
  const rawPath = match ? match[2] : trimmed;
  const cleaned = rawPath
    .replace(/^.*?\/api\/v\d+\//, "")
    .replace(/^environments\/[^/]+\//, "")
    .split("/")
    .filter((seg) => seg && !seg.startsWith("{") && !seg.startsWith(":"));
  let resource: string | undefined;
  for (let len = Math.min(2, cleaned.length); len >= 1; len--) {
    const candidate = cleaned.slice(0, len).join("/");
    resource = own(K.routeResources, candidate);
    if (resource) break;
  }
  if (!resource) {
    for (let i = cleaned.length - 1; i >= 0; i--) {
      resource = own(K.routeResources, cleaned[i]);
      if (resource) break;
    }
  }
  const methodLabel = method ? own(K.routeMethods, method) : undefined;
  const target = resource ?? K.routeFallback;
  return methodLabel ? `${methodLabel} · ${target}` : target;
}
