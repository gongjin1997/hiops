const pages = {
  delivery: "/liveops/deployDelivers/#/delivers",
  inventory: "/liveops/cmdb/",
  configs: "/liveops/config/",
  members: "/liveops/systemcfg/", releases: "/liveops/appdeploy/"
};
const previous = location.hash.slice(1);
const requested = pages[previous] || "/liveops/#/platform";
location.replace(requested);
