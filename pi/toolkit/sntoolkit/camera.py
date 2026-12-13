"""Pi camera through rpicam-apps (libcamera).

Snapshots: rpicam-still. Stream: rpicam-vid --codec mjpeg, split into
frames on the JPEG start/end markers (FF D8 / FF D9) and served as
multipart/x-mixed-replace. The stream process only runs while someone is
watching (it stops 10 s after the last viewer), and while it runs a
snapshot is just its latest frame (the camera can only be opened once).
"""

import os
import re
import shutil
import subprocess
import threading
import time

SOI, EOI = b"\xff\xd8", b"\xff\xd9"


def _bin(*names):
    for n in names:
        p = shutil.which(n)
        if p:
            return p
    return None


def detect():
    """Model of the first camera (e.g. 'ov5647', 'imx219') or None."""
    exe = _bin("rpicam-hello", "libcamera-hello")
    if not exe:
        return None
    try:
        out = subprocess.run([exe, "--list-cameras"], capture_output=True, text=True, timeout=20)
    except (OSError, subprocess.SubprocessError):
        return None
    m = re.search(r"^\s*0\s*:\s*(\S+)", out.stdout + out.stderr, re.M)
    return m.group(1) if m else None


def split_frames(buf):
    """Pull whole JPEG frames off the front of buf. Returns (frames, rest)."""
    frames = []
    while True:
        s = buf.find(SOI)
        if s < 0:
            return frames, b""
        e = buf.find(EOI, s + 2)
        if e < 0:
            return frames, buf[s:]
        frames.append(buf[s:e + 2])
        buf = buf[e + 2:]


class Camera:
    def __init__(self, model, width, height, fps, log=print):
        self.model, self.w, self.h, self.fps, self.log = model, width, height, fps, log
        self.lock = threading.Condition()
        self.frame, self.frame_at = None, 0.0
        self.viewers = 0
        self.last_viewer = 0.0
        self.proc = None
        threading.Thread(target=self._reaper, daemon=True, name="cam-reaper").start()

    # --------------------------------------------------------- stream
    def _start(self):
        exe = _bin("rpicam-vid", "libcamera-vid")
        if not exe or (self.proc and self.proc.poll() is None):
            return
        cmd = [exe, "-n", "-t", "0", "--codec", "mjpeg", "--width", str(self.w), "--height", str(self.h),
               "--framerate", str(self.fps), "-o", "-"]
        self.proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0)
        threading.Thread(target=self._pump, args=(self.proc,), daemon=True, name="cam-pump").start()
        self.log(f"camera: stream started {self.w}x{self.h} {self.fps} fps")

    def _pump(self, proc):
        buf = b""
        while True:
            chunk = proc.stdout.read(65536)
            if not chunk:
                break
            frames, buf = split_frames(buf + chunk)
            if frames:
                with self.lock:
                    self.frame, self.frame_at = frames[-1], time.time()
                    self.lock.notify_all()
            if len(buf) > 4 << 20:  # no EOI in 4 MB: resync
                buf = b""
        proc.wait()

    def _reaper(self):
        while True:
            time.sleep(2)
            with self.lock:
                idle = self.viewers == 0 and time.time() - self.last_viewer > 10
            if idle and self.proc and self.proc.poll() is None:
                self.proc.terminate()
                try:
                    self.proc.wait(5)
                except subprocess.TimeoutExpired:
                    self.proc.kill()
                self.log("camera: stream stopped (no viewers)")

    def frames(self):
        """Generator of JPEG frames for one viewer."""
        with self.lock:
            self.viewers += 1
        try:
            self._start()
            last = 0.0
            while True:
                with self.lock:
                    self.lock.wait_for(lambda: self.frame_at > last, timeout=5)
                    if self.frame_at <= last:
                        if self.proc and self.proc.poll() is not None:
                            return
                        continue
                    f, last = self.frame, self.frame_at
                yield f
        finally:
            with self.lock:
                self.viewers -= 1
                self.last_viewer = time.time()

    # --------------------------------------------------------- still
    def snapshot(self, width=1280, height=960):
        with self.lock:
            streaming = self.proc and self.proc.poll() is None
            if streaming:
                return self.frame  # the stream holds the camera; its latest frame is the snapshot
        exe = _bin("rpicam-still", "libcamera-still")
        if not exe:
            return None
        out = "/run/spectranode/snapshot.jpg"
        os.makedirs(os.path.dirname(out), exist_ok=True)
        try:
            subprocess.run([exe, "-n", "-t", "1500", "--width", str(width), "--height", str(height), "-o", out],
                           capture_output=True, timeout=30, check=True)
            with open(out, "rb") as f:
                return f.read()
        except (OSError, subprocess.SubprocessError) as e:
            self.log(f"camera: snapshot failed: {e}")
            return None
