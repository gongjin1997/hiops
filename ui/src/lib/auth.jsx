// 认证、环境上下文、导航与有效权限提供者（严格来自 /api/v1/me* 与地址栏环境，DESIGN.md 2.9 & 9.5）。
import React, { createContext, useCallback, useContext, useEffect, useMemo, useState } from "react";
import { api, envPath } from "./request/client";
import { useRouter } from "./router";

const AuthContext = createContext(null);

export function extractEnvFromPath(pathname) {
  const m = pathname.match(/^\/console\/env\/([^/]+)/);
  return m ? decodeURIComponent(m[1]) : "";
}

export function isPlatformPath(pathname) {
  return pathname.startsWith("/console/admin") || pathname.startsWith("/account") || pathname === "/console/components";
}

export function AuthProvider({ children }) {
  const { pathname, navigate } = useRouter();
  const [status, setStatus] = useState("loading"); // loading | authenticated | unauthenticated
  const [user, setUser] = useState(null);
  const [environments, setEnvironments] = useState([]);
  const [navigation, setNavigation] = useState([]);
  const [permissions, setPermissions] = useState({ platform: [], environment: [] });
  const [pendingApprovals, setPendingApprovals] = useState(0);
  const [authError, setAuthError] = useState(null);

  const urlEnvId = extractEnvFromPath(pathname);
  const defaultEnvId = useMemo(() => {
    const sel = environments.find((e) => e.selected);
    return sel?.id || environments[0]?.id || "main";
  }, [environments]);

  const activeEnvId = urlEnvId || defaultEnvId;
  const activeEnv = useMemo(
    () => environments.find((e) => e.id === activeEnvId) || null,
    [environments, activeEnvId],
  );
  const envInaccessible = Boolean(urlEnvId && status === "authenticated" && environments.length > 0 && !environments.some((e) => e.id === urlEnvId));

  const loadSession = useCallback(async () => {
    setAuthError(null);
    try {
      const me = await api.get("/me");
      const envs = await api.get("/environments").catch(() => []);
      const actor = me?.user && typeof me.user === "object" ? me.user : me;
      setUser(actor);
      setPermissions({
        platform: Array.isArray(me?.platformPermissions) ? me.platformPermissions : [],
        environment: Array.isArray(me?.envPermissions) ? me.envPermissions : [],
      });
      setEnvironments(Array.isArray(envs) ? envs : envs?.items || []);
      setStatus("authenticated");
      return { me: actor, envs: Array.isArray(envs) ? envs : envs?.items || [] };
    } catch (err) {
      if (err?.status === 401) {
        setUser(null);
        setEnvironments([]);
        setNavigation([]);
        setPermissions({ platform: [], environment: [] });
        setStatus("unauthenticated");
        return null;
      }
      setAuthError(err);
      setStatus("unauthenticated");
      return null;
    }
  }, []);

  useEffect(() => {
    loadSession();
  }, [loadSession]);

  const loadContextForEnv = useCallback(async (envId) => {
    if (status !== "authenticated") return;
    const query = envId ? { environment: envId } : undefined;
    try {
      const [navRes, permRes] = await Promise.all([
        api.get("/me/navigation", { query }),
        api.get("/me/permissions", { query }).catch(() => ({ platform: [], environment: [] })),
      ]);
      setNavigation(Array.isArray(navRes) ? navRes : navRes?.items || []);
      setPermissions({
        platform: Array.isArray(permRes?.platformPermissions)
          ? permRes.platformPermissions
          : (Array.isArray(permRes?.platform) ? permRes.platform : []),
        environment: Array.isArray(permRes?.envPermissions)
          ? permRes.envPermissions
          : (Array.isArray(permRes?.environmentPermissions) ? permRes.environmentPermissions : []),
      });
    } catch {
      // keep previous navigation on transient error
    }
    if (envId) {
      try {
        const sum = await api.get(envPath(envId, "/approvals/summary"));
        setPendingApprovals(Number(sum?.pendingMine ?? sum?.pendingTotal ?? sum?.pending ?? 0));
      } catch {
        setPendingApprovals(0);
      }
    }
  }, [status]);

  useEffect(() => {
    if (status === "authenticated" && activeEnvId) {
      loadContextForEnv(activeEnvId);
    }
  }, [status, activeEnvId, loadContextForEnv]);

  const switchEnvironment = useCallback(async (targetEnvId) => {
    if (!targetEnvId) return;
    try {
      await api.post("/session/environment", { environmentId: targetEnvId });
      setEnvironments((prev) => prev.map((e) => ({ ...e, selected: e.id === targetEnvId })));
    } catch {
      // navigate even if session preference update fails
    }
    const enc = encodeURIComponent(targetEnvId);
    if (isPlatformPath(pathname) || !urlEnvId) {
      navigate(`/console/env/${enc}/home`);
      return;
    }
    // 留在同类页面；若当前在对象详情页（> 2 段）则回到所属列表页（DESIGN.md 2.9）
    const rest = pathname.replace(/^\/console\/env\/[^/]+\//, "");
    const parts = rest.split("/").filter(Boolean);
    const targetRest = parts.length > 2 ? parts.slice(0, 2).join("/") : rest;
    navigate(`/console/env/${enc}/${targetRest}`);
  }, [pathname, urlEnvId, navigate]);

  const logout = useCallback(async () => {
    try {
      await api.post("/logout", {});
    } catch {
      // ignore
    }
    setUser(null);
    setEnvironments([]);
    setNavigation([]);
    setPermissions({ platform: [], environment: [] });
    setStatus("unauthenticated");
    navigate("/login", { replace: true });
  }, [navigate]);

  const permSet = useMemo(() => new Set([
    ...(permissions.platform || []),
    ...(permissions.environment || []),
  ]), [permissions]);

  const hasPermission = useCallback((code) => {
    if (!code) return true;
    if (Array.isArray(code)) return code.some((c) => permSet.has(c));
    return permSet.has(code);
  }, [permSet]);

  const value = useMemo(() => ({
    status,
    user,
    environments,
    activeEnvId,
    activeEnv,
    defaultEnvId,
    envInaccessible,
    navigation,
    permissions,
    pendingApprovals,
    authError,
    hasPermission,
    loadSession,
    reloadNav: () => loadContextForEnv(activeEnvId),
    switchEnvironment,
    logout,
  }), [
    status, user, environments, activeEnvId, activeEnv, defaultEnvId, envInaccessible,
    navigation, permissions, pendingApprovals, authError, hasPermission, loadSession,
    loadContextForEnv, switchEnvironment, logout,
  ]);

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth() {
  return useContext(AuthContext);
}

export function usePermission(code) {
  const { hasPermission } = useAuth();
  return hasPermission(code);
}
