"""Forward host loopback to a CPA listener inside a Docker --network none fixture."""
import os
import socketserver
import subprocess
import sys


class Relay(socketserver.BaseRequestHandler):
    def handle(self):
        # Each TCP stream owns one docker exec. Docker's client needs a pipe
        # for stdin: passing the socket as a terminal can stall shutdown.
        with subprocess.Popen(
            ["docker", "exec", "-i", sys.argv[1], "nc", "127.0.0.1", "8317"],
            stdin=subprocess.PIPE, stdout=self.request, stderr=subprocess.DEVNULL,
        ) as child:
            try:
                while chunk := self.request.recv(65536):
                    child.stdin.write(chunk)
                    child.stdin.flush()
            except (BrokenPipeError, ConnectionError):
                pass
            finally:
                child.stdin.close()


with socketserver.ThreadingTCPServer(("127.0.0.1", 0), Relay) as server:
    server.daemon_threads = True
    url = f"http://127.0.0.1:{server.server_address[1]}/management.html"
    with open(sys.argv[2] + ".tmp", "x", encoding="utf-8") as stream:
        print(url, file=stream)
    os.replace(sys.argv[2] + ".tmp", sys.argv[2])
    server.serve_forever()
