"""Small web page on the Pi: http://<pi>:8081/
  /              status page
  /sensors.json  the same payload as the MQTT sensors topic
  /snapshot.jpg  one camera frame
  /stream.mjpg   MJPEG (works in a browser <img>, VLC, the console)
"""

import html
import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PAGE = """<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1">
<title>{name}</title>
<style>body{{font:14px system-ui,sans-serif;margin:16px;background:#111;color:#ddd}}img{{max-width:100%}}
pre{{background:#1b1b1b;padding:8px;overflow:auto}}a{{color:#8cf}}</style>
<h1>{name}</h1>
{cam}
<p><a href="sensors.json">sensors.json</a></p>
<pre id=s>{js}</pre>
<script>setInterval(async()=>{{try{{const r=await fetch('sensors.json');document.getElementById('s').textContent=JSON.stringify(await r.json(),null,2)}}catch(e){{}}}},5000)</script>
"""


def serve(port, state, camera, log=print):
    """state() returns the current sensors payload (dict)."""

    class H(BaseHTTPRequestHandler):
        def log_message(self, *a):
            pass

        def _send(self, code, ctype, body):
            self.send_response(code)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("Access-Control-Allow-Origin", "*")
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            p = self.path.split("?")[0]
            if p == "/sensors.json":
                return self._send(200, "application/json", json.dumps(state(), indent=1).encode())
            if p == "/snapshot.jpg":
                img = camera.snapshot() if camera else None
                if not img:
                    return self._send(503, "text/plain", b"no camera frame\n")
                return self._send(200, "image/jpeg", img)
            if p == "/stream.mjpg":
                if not camera:
                    return self._send(404, "text/plain", b"no camera\n")
                self.send_response(200)
                self.send_header("Content-Type", "multipart/x-mixed-replace; boundary=frame")
                self.send_header("Cache-Control", "no-store")
                self.end_headers()
                try:
                    for f in camera.frames():
                        self.wfile.write(b"--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n" % len(f))
                        self.wfile.write(f)
                        self.wfile.write(b"\r\n")
                except (BrokenPipeError, ConnectionResetError):
                    pass
                return
            if p == "/":
                s = state()
                cam = '<img src="stream.mjpg" alt="camera">' if camera else "<p>No camera.</p>"
                body = PAGE.format(name=html.escape(s.get("node", "")), cam=cam, js=html.escape(json.dumps(s, indent=2)))
                return self._send(200, "text/html; charset=utf-8", body.encode())
            self._send(404, "text/plain", b"not found\n")

    srv = ThreadingHTTPServer(("0.0.0.0", port), H)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True, name="http").start()
    log(f"http: listening on :{port}")
    return srv
