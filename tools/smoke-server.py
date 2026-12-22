"""Local Telegram HTTPS fixture for the production container."""
import http.server
import ssl
import time
from pathlib import Path


class Handler(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        method = self.path.rsplit("/", 1)[-1]
        if method == "getUpdates" or (method == "getMe" and Path("/tmp/hold").exists()):
            print("waiting", method, flush=True)
            time.sleep(30)
            return
        if method not in ("getMe", "getWebhookInfo"):
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        if method == "getWebhookInfo":
            self.wfile.write(b'{"ok":true,"result":{"url":""}}')
            return
        self.wfile.write(b'{"ok":true,"result":{"id":123,"is_bot":true,"first_name":"Test","username":"Test_bot"}}')


server = http.server.ThreadingHTTPServer(("0.0.0.0", 443), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/tmp/test.crt", "/tmp/test.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
print("ready", flush=True)
server.serve_forever()
