// History API 路径路由器（DESIGN.md 2.8：路径路由、查询串同步、最近访问记录）。
import React, { createContext, useCallback, useContext, useEffect, useMemo, useState } from "react";

const RouterContext = createContext(null);

export function RouterProvider({ children }) {
  const [loc, setLoc] = useState(() => ({
    pathname: window.location.pathname,
    search: window.location.search,
    hash: window.location.hash,
  }));
  const [recent, setRecent] = useState([]);

  useEffect(() => {
    const onPop = () => {
      setLoc({
        pathname: window.location.pathname,
        search: window.location.search,
        hash: window.location.hash,
      });
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const navigate = useCallback((to, { replace = false } = {}) => {
    const url = new URL(to, window.location.origin);
    if (url.pathname === window.location.pathname && url.search === window.location.search && url.hash === window.location.hash) {
      return;
    }
    if (replace) {
      window.history.replaceState(null, "", url.pathname + url.search + url.hash);
    } else {
      window.history.pushState(null, "", url.pathname + url.search + url.hash);
    }
    setLoc({ pathname: url.pathname, search: url.search, hash: url.hash });
  }, []);

  const recordRecent = useCallback((entry) => {
    setRecent((prev) => {
      if (prev[0] && prev[0].path === entry.path && prev[0].title === entry.title) return prev;
      const next = [{ ...entry, visitedAt: Date.now() }, ...prev.filter((item) => item.path !== entry.path)];
      return next.slice(0, 8);
    });
  }, []);

  const value = useMemo(() => ({
    ...loc,
    navigate,
    recent,
    recordRecent,
  }), [loc, navigate, recent, recordRecent]);

  return <RouterContext.Provider value={value}>{children}</RouterContext.Provider>;
}

export function useRouter() {
  return useContext(RouterContext);
}

export function useSearchParams() {
  const { pathname, search, navigate } = useRouter();
  const params = useMemo(() => new URLSearchParams(search), [search]);

  const setParams = useCallback((patch, { replace = true } = {}) => {
    const next = new URLSearchParams(search);
    Object.entries(patch).forEach(([k, v]) => {
      if (v === undefined || v === null || v === "") next.delete(k);
      else next.set(k, String(v));
    });
    const qs = next.toString();
    navigate(qs ? `${pathname}?${qs}` : pathname, { replace });
  }, [pathname, search, navigate]);

  return [params, setParams];
}

export function Link({ to, className = "", children, onClick, ...rest }) {
  const { navigate } = useRouter();
  function handleClick(e) {
    if (onClick) onClick(e);
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    if (to && !to.startsWith("http://") && !to.startsWith("https://")) {
      e.preventDefault();
      navigate(to);
    }
  }
  return (
    <a href={to} className={className} onClick={handleClick} {...rest}>
      {children}
    </a>
  );
}
