"""Exercise the registered Kubernetes scripts with isolated files, without root or kernel changes."""
import hashlib
from io import BytesIO
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import Mock


class KubernetesTest(unittest.TestCase):
    def setUp(self):
        self.ns = {}
        sources = Path(__file__).resolve().parents[1] / "backend/internal/deploy/foundation/kubernetes"
        for name in ("common", "media", "host", "runtime", "control"):
            path = sources / (name + ".py")
            exec(compile(path.read_text(), str(path), "exec"), self.ns)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        self.ns.update(ROOT=self.base / "cluster", protected=lambda *args: None)

    def test_network_collisions(self):
        ns = self.ns
        for address in ("127.0.0.1", "0.0.0.0", "169.254.1.2", "255.255.255.255", "192.0.2.256", "localhost"):
            with self.subTest(address), self.assertRaises(SystemExit):
                ns["address"](address)
        host = ns["address"]("192.0.2.11")
        pods = ns["network"]("10.244.0.0/16", "pods")
        services = ns["network"]("10.96.0.0/16", "services")
        validate = ns["validate_network"]
        validate(host, pods, services, [{"dst": "default"}, {"dst": "192.0.2.0/24"}])
        for conflict in ("10.244.1.0/24", "10.96.0.1", "10.0.0.0/8"):
            with self.assertRaisesRegex(SystemExit, "路由"):
                validate(host, pods, services, [{"dst": conflict}])
        with self.assertRaisesRegex(SystemExit, "重叠"):
            validate(host, pods, pods, [])

    @staticmethod
    def put(tar, key, data, link=False):
        member = tarfile.TarInfo(key)
        if link:
            member.type = tarfile.SYMTYPE
            member.linkname = "../foreign"
        else:
            member.size = len(data)
        tar.addfile(member, BytesIO(data))

    def media(self, corruption):
        package = self.base / "bundle.tgz"
        names = sorted(self.ns["PROGRAMS"] | {"images.tar"})
        payload = b"data"
        lock = {"version": self.ns["VERSION"], "arch": "amd64",
                "files": {n: {"bytes": "4", "sha256": hashlib.sha256(payload).hexdigest()} for n in names},
                "images": {self.ns["PREFIX"] + str(i): "sha256:" + str(i) * 64 for i in range(7)}}
        with tarfile.open(package, "w:gz") as tar:
            self.put(tar, "manifest.json", json.dumps(lock).encode())
            for i, name in enumerate(names):
                if i or corruption != "missing":
                    self.put(tar, name, b"oops" if not i and corruption == "sha" else payload,
                             not i and corruption == "link")
            if corruption in ("duplicate", "traversal"):
                self.put(tar, names[0] if corruption == "duplicate" else "../foreign", payload)
        return package

    def test_partial_media_does_not_claim_host_or_write_outside_install(self):
        ns = self.ns
        for issue in ("sha", "link", "duplicate", "traversal", "missing", "arch"):
            with self.subTest(issue), self.assertRaises(SystemExit):
                ns["claim"]({}, self.media(issue), "arm64" if issue == "arch" else "amd64")
            self.assertFalse(ns["ROOT"].exists())
            self.assertFalse((self.base / "foreign").exists())

    def test_retry_checks_identity_and_never_overwrites_a_foreign_config(self):
        package = self.media(None)
        ns = self.ns
        initial = ns["claim"]({"instance": "one"}, package, "amd64")
        ns["unpack"] = Mock(side_effect=AssertionError("must not unpack again"))
        self.assertEqual(ns["claim"]({"instance": "one"}, package, "amd64"), initial)
        with self.assertRaisesRegex(SystemExit, "其他实例"):
            ns["claim"]({"instance": "another"}, package, "amd64")
        config = self.base / "unit"
        ns["write_once"](config, "original")
        with self.assertRaisesRegex(SystemExit, "保留原文件"):
            ns["write_once"](config, "alternate")
        self.assertEqual(config.read_text(), "original")

    def test_interrupted_control_plane_resumes_at_the_failed_phase(self):
        ns = self.ns
        actions = []
        def partial(args, *unused):
            name = " ".join(args[3:args.index("--config")])
            actions.append(name)
            if name == "etcd local" and actions.count(name) == 1:
                raise SystemExit("interrupted")
        ns.update(call=partial, wait_ready=Mock(), bridge=Mock(), check_endpoint=Mock())
        args = ("192.0.2.11", 6443, "test", "10.244.0.0/16", "10.96.0.0/16")
        with self.assertRaisesRegex(SystemExit, "interrupted"):
            ns["initialize"](*args)
        ns["initialize"](*args)
        self.assertEqual(actions, ["preflight", "certs all", "kubeconfig all", "etcd local", "etcd local",
                                   "kubelet-start", "control-plane apiserver", "upload-config all",
                                   "control-plane controller-manager", "control-plane scheduler", "mark-control-plane", "kubelet-finalize all", "addon all"])
        self.assertIn("imagePullPolicy: Never", (ns["ROOT"] / "init.yaml").read_text())

    def test_system_components_require_current_observed_state_and_all_replicas(self):
        check = self.ns["replicas_ready"]
        dns = {"kind": "Deployment", "metadata": {"generation": 2}, "spec": {"replicas": 2},
               "status": {"observedGeneration": 2, "readyReplicas": 2}}
        proxy = {"kind": "DaemonSet", "metadata": {"generation": 3},
                 "status": {"observedGeneration": 3, "desiredNumberScheduled": 1, "numberReady": 1}}
        self.assertTrue(check(dns))
        self.assertTrue(check(proxy))
        self.assertFalse(check({}))
        dns["status"]["observedGeneration"] = 1
        self.assertFalse(check(dns))
        proxy["status"]["numberReady"] = 0
        self.assertFalse(check(proxy))
        proxy["status"]["desiredNumberScheduled"] = 0
        self.assertFalse(check(proxy))

    def test_diagnostics_identify_the_blocked_component(self):
        ns = self.ns
        ns.update(api_issue=lambda: None, control_ready=lambda nodes, host: True,
                  api=lambda path: {"gitVersion": "v1.37.4"} if path == "/version" else {},
                  replicas_ready=Mock(side_effect=[False, True, False, True, True]))
        self.assertIn("CoreDNS", ns["cluster_issue"]("192.0.2.11"))
        self.assertIn("kube-proxy", ns["cluster_issue"]("192.0.2.11"))
        self.assertIsNone(ns["cluster_issue"]("192.0.2.11"))

    def test_node_ready_requires_the_right_control_plane(self):
        check = self.ns["control_ready"]
        address = "192.0.2.11"
        node = {"metadata": {"labels": {"node-role.kubernetes.io/control-plane": ""}},
                "status": {"addresses": [{"type": "InternalIP", "address": address}],
                           "conditions": [{"type": "Ready", "status": "True"}]}}
        self.assertTrue(check([node], address))
        self.assertFalse(check([node], "192.0.2.12"))
        node["status"]["conditions"][0]["status"] = "False"
        self.assertFalse(check([node], address))


if __name__ == "__main__":
    unittest.main()
