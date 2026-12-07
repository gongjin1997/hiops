import routes from "../../internal/businesspage/routes.json";

const businessPaths = new Set(routes.documents);
export const portalHome = "/liveops/#/platform";
export const consolePrefix = "/console";
export const accountHome = "/account";
export const loginPath = "/login";
export const activatePath = "/activate";
export const systemHome = "/liveops/systemcfg/";
export const environmentSettingsHash = "#/systemcfg/environments";
export const environmentHome = systemHome + environmentSettingsHash;

export const hostSoftwareHash = "#/systemcfg/hostSoftware";
export const saltMinionHash = "#/systemcfg/saltMinions";
export const componentTemplatesHash = "#/systemcfg/componentTemplates";
export const specHistoryHash = "#/systemcfg/specHistory";
export const integrationsHash = "#/systemcfg/integrations";
export const schedulesHash = "#/admin/timedtask";
export const permissionsHash = "#/systemcfg/authManager";
const legacyPermissions = {
  "#/admin/role": "roles",
  "#/admin/perm": "perms",
  "#/admin/appPerm": "sources",
};

export function settingsRoute() {
  const [fragment, query] = location.hash.split("?");
  const hash = fragment.replace(/\/$/, "");
  if (hash === schedulesHash || hash === hostSoftwareHash || hash === saltMinionHash) {
    const search = new URLSearchParams(location.search);
    const values = search.getAll("viewEnvironment");
    const environment = values.length > 1 ? "" : values[0] ?? null;
    if (hash === schedulesHash) return { section: "schedules", environment };
    if (hash === saltMinionHash) return { section: "saltMinions", environment };
    const enrollment = search.get("hostEnrollment") === "1";
    const cmdbAsset = enrollment && (search.has("cmdbHost") || search.has("cmdbAddress"))
      ? { name: search.get("cmdbHost") || "", address: search.get("cmdbAddress") || "" } : null;
    return { section: "hostSoftware", environment, enrollment, cmdbAsset };
  }
  if (hash === "#/admin/user") return { section: "users" };
  if (hash === componentTemplatesHash || hash === "#/templateConfig/component") return { section: "componentTemplates" };
  if (hash === specHistoryHash || hash === "#/systemcfg/specConfig/history" || hash === "#/envConfig/specConfig/history") return { section: "specHistory" };
  if (hash === integrationsHash) return { section: "integrations" };
  if (hash === "#/apiConfig/apiManage" || hash.startsWith("#/apiConfig/apiManage/")) {
    const suffix = hash.slice("#/apiConfig/apiManage".length);
    location.replace("/liveops/nodemanage/#/nodemanage/apiManage" + suffix + (query ? "?" + query : ""));
    return { section: "environments" };
  }
  const legacyCatalog = legacyPermissions[hash];
  if (hash !== permissionsHash && !legacyCatalog) return { section: "environments" };
  const search = new URLSearchParams(location.search);
  const legacySearch = new URLSearchParams(query);
  const environment = search.get("environment") ?? legacySearch.get("environment");
  const app = search.get("app") || legacySearch.get("app") || "";
  const view = legacyCatalog ? "policies" : search.get("view") || (app ? "applications" : "members");
  const catalog = legacyCatalog || search.get("catalog");
  return {
    section: "permissions", environment, app,
    view: ["policies", "applications"].includes(view) ? view : "members",
    catalog: ["perms", "sources"].includes(catalog) ? catalog : "roles",
  };
}

export function hostSoftwareLink(environment, enrollment = false) {
  const search = new URLSearchParams();
  if (environment != null) search.set("viewEnvironment", environment);
  if (enrollment) search.set("hostEnrollment", "1");
  return systemHome + (search.size ? "?" + search : "") + hostSoftwareHash;
}

export function schedulesLink(environment) {
  const scope = environment ? "?" + new URLSearchParams({viewEnvironment: environment}) : "";
  return systemHome + scope + schedulesHash;
}

export function saltMinionLink(environment) {
  const search = environment == null ? "" : "?" + new URLSearchParams({viewEnvironment: environment});
  return systemHome + search + saltMinionHash;
}

export function permissionsLink(environment, view = "members", catalog = "roles", app = "") {
  const search = new URLSearchParams();
  if (environment) search.set("environment", environment);
  if (view !== "members") search.set("view", view);
  if (view === "policies" && catalog !== "roles") search.set("catalog", catalog);
  if (view === "applications" && app) search.set("app", app);
  return systemHome + (search.size ? "?" + search.toString() : "") + permissionsHash;
}

export function landingPage(user, environments) {
  if (environments.length) return portalHome;
  return user.isAdmin ? environmentHome : accountHome;
}

export function loginTarget() {
  const url = new URL(location.href);
  const params = url.searchParams;
  // Old IAM bookmarks put their return address after #/login.
  const oldParams = url.hash.startsWith("#/login?") ? new URLSearchParams(url.hash.slice(8)) : null;
  const value = params.get("returnTo") || params.get("redirect") || oldParams?.get("redirect");
  if (!value) return "";
  try {
    const target = new URL(value, location.origin);
    if (target.origin !== location.origin || target.username || target.password) return "";
    const folder = target.pathname.replace(/\/index\.html$/, "/").replace(/\/?$/, "/");
    if (folder === consolePrefix + "/" || folder.startsWith(consolePrefix + "/")) {
      return target.pathname + target.search + target.hash;
    }
    if (businessPaths.has(folder) || folder === accountHome + "/" || folder === "/") {
      return (folder === accountHome + "/" ? accountHome : folder) + target.search + target.hash;
    }
  } catch { /* A malformed bookmark opens the normal landing page. */ }
  return "";
}

export function authLink(path) {
  const target = loginTarget();
  return target ? path + "?returnTo=" + encodeURIComponent(target) : path;
}
