import React, { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { consolePrefix, settingsRoute, systemHome } from "./entry-path";
import Identity from "./identity";
import { SystemAdmin } from "./system-admin";
import "./style.css";

function SettingsPage() {
  const [route, setRoute] = useState(settingsRoute);
  useEffect(() => {
    const change = () => setRoute(settingsRoute());
    window.addEventListener("hashchange", change);
    window.addEventListener("popstate", change);
    return () => {
      window.removeEventListener("hashchange", change);
      window.removeEventListener("popstate", change);
    };
  }, []);

  function navigate(href) {
    if (new URL(href, location.origin).href === location.href) return;
    history.pushState(null, "", href);
    setRoute(settingsRoute());
  }

  return <SystemAdmin route={route} navigate={navigate} />;
}

const isConsole = location.pathname === consolePrefix || location.pathname.startsWith(consolePrefix + "/");
const app = location.pathname === systemHome || isConsole ? <SettingsPage /> : <Identity />;
createRoot(document.getElementById("root")).render(app);
