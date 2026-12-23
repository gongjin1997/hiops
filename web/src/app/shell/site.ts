import { msg } from "@/i18n";
import type { SiteBootstrapInfo } from "@/lib/auth";

const T = msg.shell.site;
const zones = msg.release.schedules.zoneNames;

export function describeSite(site: SiteBootstrapInfo | undefined, pending: boolean, failed: boolean) {
  if (!site) {
    const status = pending ? T.loading : failed ? T.failed : T.missing;
    return { name: status, zone: "", id: "", invalid: false, defaulted: false, stale: false };
  }
  const name = site.name?.trim() || T.unnamed;
  const configured = site.timezone?.trim();
  const id = configured || "Asia/Shanghai";
  let invalid = false;
  try {
    new Intl.DateTimeFormat(undefined, { timeZone: id });
  } catch {
    invalid = true;
  }
  const zone = invalid ? T.invalid : Object.hasOwn(zones, id) ? zones[id] : id;
  return { name, zone, id, invalid, defaulted: !configured, stale: failed };
}
