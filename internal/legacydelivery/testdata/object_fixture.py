"""Loopback Signature V2 object fixture shared by the release and Go test clients."""
import base64
import hashlib
import hmac
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import sys
from urllib.parse import unquote

class Objects(BaseHTTPRequestHandler):
    def do_POST(self):
        data = json.loads(self.rfile.read(int(self.headers.get("Content-Length","0"))))
        if self.path != "/models" or self.headers.get("appid") != "fixture-app" or self.headers.get("userid") != "fixture-user":
            self.send_error(400)
            return
        if self.headers.get("appKey") == "query" and self.headers.get("Ops-Appid") == data.get("appId"):
            body = {"code":"200","message":"ok","data":[data],"meta":{"total":1}}
        elif self.headers.get("appKey") == "import":
            body = {"code":"200","data":{"type":"app" if data.get("jsonPath")=="app.json" else "model","id":"fixture-id"}}
        else:
            self.send_error(400)
            return
        result=json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Length",str(len(result)))
        self.end_headers()
        self.wfile.write(result)

    def do_GET(self):
        headers = {k.lower(): v for k, v in self.headers.items()}
        amz = "".join(f"{k}:{v.strip()}\n" for k, v in sorted(headers.items()) if k.startswith("x-amz-"))
        date = "" if "x-amz-date" in headers else headers.get("date", "")
        canonical = "GET\n" + headers.get("content-md5", "") + "\n" + headers.get("content-type", "") + "\n" + date + "\n" + amz + self.path
        sig = base64.b64encode(hmac.digest(b"fixture-secret", canonical.encode(), hashlib.sha1)).decode()
        if not hmac.compare_digest(headers.get("authorization", ""), "AWS fixture-id:" + sig):
            self.send_error(403)
            return
        files = {"/projects/中文 1.json":json.dumps({"name":"Obs导入","type":"deploy","version":"v1","optionTrack":{"currentHistory":{"from":"obs"}}},ensure_ascii=False).encode(),"/second/empty.json":b""}
        sheet = Path(sys.argv[1]).parent / "services.xlsx"
        if sheet.is_file():
            files["/projects/services.xlsx"] = sheet.read_bytes()
        spec = Path(sys.argv[1]).parent / "specification.xlsx"
        if spec.is_file():
            files["/projects/服务规格.xlsx"] = spec.read_bytes()
            files["/alternate/服务规格.xlsx"] = spec.read_bytes()
        if unquote(self.path) not in files:
            self.send_error(404)
            return
        body = files[unquote(self.path)]
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("ETag", '"' + hashlib.md5(body).hexdigest() + '"')
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, fmt, *args):
        pass

server = ThreadingHTTPServer(("127.0.0.1",0),Objects)
Path(sys.argv[1]).write_text(f"http://127.0.0.1:{server.server_port}")
server.serve_forever()
