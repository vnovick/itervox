"""An empty Linear workspace on loopback for the manual-setup video.

Answers every GraphQL request with empty connections, so the daemon polls,
finds no issues and starts no agent. Nothing reaches linear.app.

    python3 demo/cli-videos/linear-stub.py 18765
"""
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

EMPTY = {"nodes": [], "pageInfo": {"hasNextPage": False, "endCursor": None}}
DATA = {
    "viewer": {"id": "user-1", "name": "Itervox", "email": "agent@example.com"},
    "issues": EMPTY,
    "teams": EMPTY,
    "projects": EMPTY,
    "workflowStates": EMPTY,
    "users": EMPTY,
    "issueLabels": EMPTY,
}


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        body = json.dumps({"data": DATA}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
