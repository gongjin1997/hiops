const pages = {
  delivery: "/liveops/deployDelivers/#/delivers",
  inventory: "/liveops/cmdb/", nodes: "/liveops/nodemanage/",
  configs: "/liveops/config/", settings: "/liveops/liveopsIac/",
  members: "/liveops/systemcfg/", releases: "/liveops/appdeploy/"
};
const previous = location.hash.slice(1);
const requested = pages[previous] || "/liveops/#/platform";
location.replace(requested);
