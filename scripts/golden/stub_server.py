"""A plain-HTTP stub that answers every request with one fixed status.

Used only by scripts/capture-golden.sh, and run as `python3 -I`:

    python3 -I stub_server.py <status> <port-file>

It binds 127.0.0.1 on a port the kernel picks, writes that port number to
<port-file> once it is listening, and then answers every request, whatever its
method or path, with <status> and a short plain-text body until it is killed.
It never listens on any other address.
"""

import http.server
import os
import sys


def main(argv):
    if len(argv) != 3:
        sys.stderr.write("usage: stub_server.py <status> <port-file>\n")
        return 2
    status = int(argv[1])
    port_file = argv[2]
    body = ("stub %d\n" % status).encode("ascii")

    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def _answer(self):
            length = int(self.headers.get("Content-Length") or 0)
            if length > 0:
                self.rfile.read(length)
            self.send_response(status)
            self.send_header("Content-Type", "text/plain; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Connection", "close")
            self.end_headers()
            if self.command != "HEAD":
                self.wfile.write(body)
            self.close_connection = True

        do_GET = _answer
        do_HEAD = _answer
        do_POST = _answer
        do_PUT = _answer
        do_PATCH = _answer
        do_DELETE = _answer
        do_OPTIONS = _answer

        def log_message(self, format, *args):
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    tmp = port_file + ".tmp"
    with open(tmp, "w", encoding="ascii") as f:
        f.write("%d\n" % server.server_address[1])
    os.replace(tmp, port_file)
    server.serve_forever()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
