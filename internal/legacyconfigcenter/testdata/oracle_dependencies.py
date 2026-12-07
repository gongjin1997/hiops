"""Loopback substitutes for Elasticsearch storage and IAM/CMDB transport."""
import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit, unquote


def field(value, key, id):
    if key == "_id":
        return id
    for part in key.removesuffix(".keyword").split("."):
        value = value.get(part) if isinstance(value, dict) else None
    return value


def matches(query, value, id):
    if not query or "match_all" in query:
        return True
    if "bool" in query:
        conditions = query["bool"]
        must = conditions.get("must", []) + conditions.get("filter", [])
        must_not = conditions.get("must_not", [])
        should = conditions.get("should", [])
        minimum = int(conditions.get("minimum_should_match", 0 if must or not should else 1))
        return (all(matches(q, value, id) for q in must)
                and not any(matches(q, value, id) for q in must_not)
                and sum(matches(q, value, id) for q in should) >= minimum)
    if "term" in query:
        key, expected = next(iter(query["term"].items()))
        return field(value, key, id) == (expected["value"] if isinstance(expected, dict) else expected)
    if "terms" in query:
        key, expected = next(iter(query["terms"].items()))
        return field(value, key, id) in expected
    raise ValueError("unsupported query " + repr(query))


def merge(original, update):
    for key, value in update.items():
        if isinstance(value, dict) and isinstance(original.get(key), dict):
            merge(original[key], value)
        else:
            original[key] = value


indexes = {}
pushes = []
lock = threading.RLock()
shards = {"total": 1, "successful": 1, "skipped": 0, "failed": 0}


class Dependency(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def respond(self, value, status=200):
        body = json.dumps(value, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-Elastic-Product", "Elasticsearch")
        self.end_headers()
        self.wfile.write(body)

    def route(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length) or "{}")
        path = [unquote(part) for part in urlsplit(self.path).path.split("/") if part]
        with lock:
            if not path:
                self.respond({"name": "oracle", "cluster_name": "isolated-oracle", "cluster_uuid": "fixture",
                              "tagline": "You Know, for Search",
                              "version": {"number": "7.10.2", "build_flavor": "default",
                                          "build_type": "tar", "build_hash": "fixture",
                                          "build_date": "2022-01-01T00:00:00.000000Z", "build_snapshot": False,
                                          "lucene_version": "8.7.0",
                                          "minimum_wire_compatibility_version": "6.8.0",
                                          "minimum_index_compatibility_version": "6.0.0-beta1"}})
                return
            if path == ["runtime"]:
                self.runtime(body)
                return
            if path == ["fixture"]:
                self.respond({"indexes": indexes, "pushes": pushes})
                return
            if len(path) < 2:
                self.respond({"error": str(path)}, 404)
                return
            index, operation = path[:2]
            docs = indexes.setdefault(index, {})
            if operation == "_search":
                rows = [(id, row) for id, row in docs.items() if matches(body.get("query"), row, id)]
                for sort in reversed(body.get("sort", [])):
                    key, directions = next(iter(sort.items()))
                    descending = directions.get("order") == "desc"
                    have = [item for item in rows if field(item[1], key, item[0]) is not None]
                    null = [item for item in rows if field(item[1], key, item[0]) is None]
                    rows = sorted(have, key=lambda item: field(item[1], key, item[0]), reverse=descending) + null
                start, size = body.get("from", 0), body.get("size", 10)
                if start + size > 10000:
                    self.respond({"error": {"type": "illegal_argument_exception", "reason": "Result window is too large"}, "status": 400}, 400)
                    return
                hits = [{"_id": id, "_type": "_doc", "_score": None, "_index": index, "_source": row,
                         "sort": [field(row, key, id) for order in body.get("sort", []) for key in order]}
                        for id, row in rows[start:start + size]]
                self.respond({"took": 0, "timed_out": False, "_shards": shards,
                              "hits": {"total": {"value": len(rows), "relation": "eq"}, "max_score": None, "hits": hits}})
                return
            if operation == "_delete_by_query":
                ids = [id for id, row in docs.items() if matches(body.get("query"), row, id)]
                for id in ids:
                    del docs[id]
                self.respond({"took": 0, "timed_out": False, "total": len(ids), "deleted": len(ids),
                              "batches": 1, "version_conflicts": 0, "noops": 0,
                              "retries": {"bulk": 0, "search": 0}, "throttled_millis": 0,
                              "requests_per_second": -1, "throttled_until_millis": 0, "failures": []})
                return
            if len(path) < 3:
                self.respond({"error": str(path)}, 404)
                return
            id = path[2]
            base = {"_index": index, "_type": "_doc", "_id": id, "_version": 1,
                    "_seq_no": 0, "_primary_term": 1}
            if operation == "_update":
                if id not in docs:
                    self.respond({"error": {"type": "document_missing_exception",
                                            "reason": "document missing"}, "status": 404}, 404)
                    return
                merge(docs[id], body["doc"])
                self.respond(dict(base, result="updated", _shards=shards))
            elif self.command == "GET":
                if id not in docs:
                    self.respond({"_index": index, "_type": "_doc", "_id": id, "found": False}, 404)
                    return
                self.respond(dict(base, found=True, _source=docs[id]))
            else:
                existing = id in docs
                docs[id] = body
                self.respond(dict(base, result="updated" if existing else "created", _shards=shards), 200 if existing else 201)

    def runtime(self, body):
        key = self.headers.get("appKey", "")
        if key == "token":
            self.respond({"access_token": "synthetic"})
        elif key == "enterprises":
            self.respond({"data": [{"attributes": {"name": "tenant", "display_name_cn": "企业"}}],
                          "meta": {"count": 1}})
        elif key == "projects":
            self.respond({"data": [{"id": "project", "attributes": {"name": "项目", "name_en": "Project"}}],
                          "meta": {"count": 1}})
        elif key == "base":
            def node(name, code, type, children=()):
                return {"display_name_cn": name, "module_name": type,
                        "ext_attributes": [{"attr_name": "code", "value_en": code}], "child_node": children}
            data = node("IAM企业", "tenant", "enterprise", [
                node("IAM账号", "account-1", "account", [node("IAM区域", "region-1", "region")])])
            self.respond({"data": {"attributes": data}})
        elif key == "push":
            pushes.append(body)
            self.respond({"ok": True})
        else:
            self.respond({"error": "unexpected runtime operation"}, 404)

    def dispatch(self):
        try:
            self.route()
        except Exception:
            import traceback
            traceback.print_exc()
            self.respond({"error": {"type": "oracle_error", "reason": "unsupported fixture operation"}, "status": 500}, 500)

    do_GET = dispatch
    do_POST = dispatch
    do_PUT = dispatch
    do_DELETE = dispatch


server = ThreadingHTTPServer(("127.0.0.1", 0), Dependency)
print(server.server_port, flush=True)
server.serve_forever()
