"""spectranode-features: pick what this Pi runs, then keep it healthy.

At start it reads the board (/proc/device-tree/model) and RAM, picks a
profile (zero2, pi3, pi4, pi5), works out which features and which services
of the standard Docker stack fit (pi/features/profiles.toml, or
deploy/profiles/profiles.toml once the station port defines it) and starts
them with docker compose. Then every 20 s the governor looks at free RAM,
CPU, SoC temperature and the firmware throttle bits. When the Pi is short
on RAM, pegged, hot or under-volted it dials back one level (stops the
lowest-priority services, switches whisper to the reduced settings), and
after 10 healthy minutes it steps back up.

Everything it decides and changes is logged and published, retained, on
<prefix>/node/<name>/features, and written to /run/spectranode/features.json.

It never runs `docker compose ... --remove-orphans` and only stops the
services listed in the profile table.
"""

import argparse
import json
import os
import shutil
import socket
import subprocess
import sys
import time

from . import VERSION, config, health

try:
    import tomllib
except ImportError:  # pragma: no cover
    import tomli as tomllib

STACK = os.environ.get("SPECTRANODE_DIR", "/opt/spectranode")
PROFILE_PATHS = [os.path.join(STACK, "deploy/profiles/profiles.toml"),
                 os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "features", "profiles.toml"),
                 os.path.join(STACK, "pi/features/profiles.toml")]
RUN = "/run/spectranode/features.json"
ENV_DIR = "/etc/spectranode"
TIERS = ["zero2", "pi3", "pi4", "pi5"]
LEVELS = {0: "normal", 1: "reduced", 2: "minimal", 3: "survival"}
# level -> services with priority >= this are stopped
DROP_FROM = {0: 99, 1: 5, 2: 4, 3: 3}


def log(msg):
    print(msg, flush=True)


# ------------------------------------------------------------ profiles

def load_profiles(paths=None):
    for p in paths or PROFILE_PATHS:
        if os.path.exists(p):
            with open(p, "rb") as f:
                d = tomllib.load(f)
            d["_path"] = os.path.abspath(p)
            return d
    raise FileNotFoundError("no profiles.toml")


def board():
    model = ""
    try:
        with open("/proc/device-tree/model") as f:
            model = f.read().rstrip("\x00").strip()
    except OSError:
        pass
    mem = health.meminfo().get("MemTotal", 0) // 1024
    return model, mem, os.uname().machine


def pick_profile(model, mem_mb, profiles, forced="auto"):
    """(profile key, why). The board family sets the ceiling, RAM can pull it
    down a tier (a 1 GB Pi 4 gets the pi3 set)."""
    if forced != "auto":
        return forced, "set in spectranode.toml"
    fam = None
    for key in TIERS:
        for b in profiles["profiles"].get(key, {}).get("boards", []):
            if model.startswith(b):
                fam = key
                break
        if fam:
            break
    # RAM only ever pulls a board down into the small tiers
    mem_tier = next((k for k in TIERS[:2] if mem_mb <= profiles["profiles"][k].get("max_mem_mb", 0)), None)
    if fam is None:
        fam = mem_tier or ("pi5" if mem_mb > 4500 else "pi4")
        return fam, f"unknown board {model!r}; picked by RAM ({mem_mb} MB)"
    if mem_tier and TIERS.index(mem_tier) < TIERS.index(fam):
        return mem_tier, f"{model}: {fam} board but only {mem_mb} MB RAM"
    return fam, f"{model}, {mem_mb} MB RAM"


def plan(cfg, profiles, key, mem_mb, level=0):
    """What should run. Pure: no system access. Returns a dict with
    features, services (sorted), env per project, notes."""
    prof = profiles["profiles"][key]
    want = cfg["features"]
    pf = prof.get("features", {})
    notes = []
    feats = {}
    for f in ("toolkit", "station", "hub", "scanner"):
        v = want[f]
        feats[f] = (v == "on") if v != "auto" else bool(pf.get(f, False))
    w = want["whisper"] if want["whisper"] != "auto" else pf.get("whisper", "off")
    if w == "local" and mem_mb < prof.get("whisper_min_mem_mb", 0):
        w2 = "remote" if want["whisper_url"] else "off"
        notes.append(f"whisper local needs {prof['whisper_min_mem_mb']} MB, this Pi has {mem_mb}; using {w2}")
        w = w2
    if w == "remote" and not want["whisper_url"]:
        notes.append("whisper remote but no features.whisper_url; transcription off")
        w = "off"
    feats["whisper"] = w
    if feats["scanner"] and not feats["station"]:
        notes.append("scanner needs the station; scanner off")
        feats["scanner"] = False

    drop = DROP_FROM[level]
    services, stopped = [], []
    for name, s in profiles.get("services", {}).items():
        f = s["feature"]
        on = feats["whisper"] == "local" if f == "whisper" else feats.get(f, False)
        if not on or name in prof.get("skip", []):
            continue
        if s["priority"] >= drop:
            stopped.append(name)
            continue
        services.append(name)
    env = dict(prof.get("env", {}))
    if level:
        env.update(prof.get("reduced_env", {}))
    if feats["whisper"] == "remote":
        env["WHISPER_URL"] = want["whisper_url"]
    elif feats["whisper"] == "off":
        env["SCANNER_TRANSCRIBE"] = "false"
    build = want["build_on_device"]
    build_ok = (build == "on") or (build == "auto" and prof.get("build_on_device", False))
    return {"profile": key, "level": level, "level_name": LEVELS[level], "features": feats,
            "services": sorted(services), "dropped_by_governor": sorted(stopped),
            "env": env, "build_on_device": build_ok, "notes": notes}


# ------------------------------------------------------------ governor

class Governor:
    """Pure decision logic; feed it samples, it says the level."""

    BAD_SAMPLES = 3        # 3 x 20 s = 1 minute of trouble before stepping down
    GOOD_SECONDS = 600     # 10 minutes healthy before stepping back up

    def __init__(self, thresholds, max_level=3):
        self.t = thresholds
        self.level = 0
        self.bad = 0
        self.good_since = None
        self.max_level = max_level

    def problems(self, s):
        out = []
        if s.get("mem_avail_pct") is not None and s["mem_avail_pct"] < self.t.get("mem_low_pct", 10):
            out.append(f"RAM {s['mem_avail_pct']:.0f}% free")
        if s.get("cpu_pct") is not None and s["cpu_pct"] > self.t.get("cpu_high_pct", 95):
            out.append(f"CPU {s['cpu_pct']:.0f}%")
        if s.get("temp_c") is not None and s["temp_c"] > self.t.get("temp_high_c", 80):
            out.append(f"SoC {s['temp_c']:.0f} C")
        th = s.get("throttled") or {}
        if th.get("under_voltage"):
            out.append("under-voltage")
        if th.get("throttled") or th.get("freq_capped"):
            out.append("throttled")
        return out

    def healthy(self, s):
        return (not self.problems(s)) and (s.get("mem_avail_pct") is None or s["mem_avail_pct"] >= self.t.get("mem_ok_pct", 20)) \
            and (s.get("cpu_pct") is None or s["cpu_pct"] < 75)

    def step(self, s, now):
        """Returns (new_level, reason) when the level changes, else None.
        Under-voltage acts at once: a brown-out corrupts SD cards."""
        p = self.problems(s)
        if p:
            self.good_since = None
            self.bad += 1
            urgent = "under-voltage" in p
            if (self.bad >= self.BAD_SAMPLES or urgent) and self.level < self.max_level:
                self.level += 1
                self.bad = 0
                return self.level, "dialing back: " + ", ".join(p)
            return None
        self.bad = 0
        if not self.healthy(s):
            self.good_since = None
            return None
        if self.good_since is None:
            self.good_since = now
        if self.level and now - self.good_since >= self.GOOD_SECONDS:
            self.level -= 1
            self.good_since = now
            return self.level, "healthy for 10 min: stepping back up"
        return None


class Sampler:
    def __init__(self):
        self.prev = None

    def cpu_pct(self):
        with open("/proc/stat") as f:
            v = [int(x) for x in f.readline().split()[1:]]
        idle, total = v[3] + v[4], sum(v)
        out = None
        if self.prev:
            dt, di = total - self.prev[1], idle - self.prev[0]
            out = 100.0 * (1 - di / dt) if dt else None
        self.prev = (idle, total)
        return out

    def sample(self):
        m = health.meminfo()
        s = {"mem_avail_pct": 100.0 * m.get("MemAvailable", 0) / max(1, m.get("MemTotal", 1)),
             "mem_avail_mb": m.get("MemAvailable", 0) // 1024, "cpu_pct": self.cpu_pct()}
        try:
            with open("/sys/class/thermal/thermal_zone0/temp") as f:
                s["temp_c"] = int(f.read()) / 1000
        except OSError:
            s["temp_c"] = None
        s["throttled"] = health.throttled()
        return s


# ------------------------------------------------------------ docker

def docker_ok():
    if not shutil.which("docker"):
        return False, "docker is not installed"
    r = subprocess.run(["docker", "info", "--format", "{{.ServerVersion}}"], capture_output=True, text=True, timeout=30)
    return (r.returncode == 0, r.stdout.strip() if r.returncode == 0 else r.stderr.strip()[:200])


def compose_args(profiles, project, services):
    pj = profiles["projects"][project]
    d = os.path.join(STACK, pj["dir"])
    files = list(pj["files"])
    names = {s.split("/", 1)[1] for s in services if s.startswith(project + "/")}
    if "scanner" in names:
        files += pj.get("scanner_files", [])
    if "whisper" in names:
        files += pj.get("whisper_files", [])
    args = ["docker", "compose", "-p", project, "--project-directory", d]
    for f in files:
        args += ["-f", os.path.join(d, f)]
    for e in (os.path.join(d, ".env"), os.path.join(ENV_DIR, f"features-{project}.env")):
        if os.path.exists(e):
            args += ["--env-file", e]
    return args


def run(cmd, timeout=1800):
    log("+ " + " ".join(cmd))
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return 124, "timed out"
    out = (r.stdout + r.stderr).strip()
    if out:
        log("  " + out[-600:].replace("\n", "\n  "))
    return r.returncode, out


def running_services():
    r = subprocess.run(["docker", "ps", "--format", '{{.Label "com.docker.compose.project"}}/{{.Label "com.docker.compose.service"}}'],
                       capture_output=True, text=True, timeout=30)
    return set(r.stdout.split()) if r.returncode == 0 else set()


def primary_ip():
    a = health.addresses()
    for k in ("eth0", "wlan0", "end0"):
        if a.get(k):
            return a[k][0]
    return next((v[0] for v in a.values()), "127.0.0.1")


class Manager:
    def __init__(self, cfg_path=None, dry=False):
        self.cfg_path, self.dry = cfg_path, dry
        self.changes = []
        self.bus = None
        self.state = {}

    def note(self, action, reason=""):
        t = time.strftime("%Y-%m-%dT%H:%M:%S")
        self.changes = (self.changes + [{"time": t, "action": action, "reason": reason}])[-30:]
        log(f"{action}" + (f" ({reason})" if reason else ""))

    def write_env(self, p, cfg):
        name = socket.gethostname()
        hub_host = primary_ip() if p["features"]["hub"] else (cfg["mqtt"]["url"].split("//")[-1].split(":")[0] or "localhost")
        env = {"NODE_NAME": name, "HUB_HOST": hub_host, "TZ": cfg["node"]["timezone"] or "UTC"}
        env.update(p["env"])
        text = "# written by spectranode-features; edit spectranode.toml or profiles.toml instead\n" + \
               "".join(f"{k}={v}\n" for k, v in sorted(env.items()))
        if self.dry:
            return
        os.makedirs(ENV_DIR, exist_ok=True)
        for project in ("node", "hub"):
            with open(os.path.join(ENV_DIR, f"features-{project}.env"), "w") as f:
                f.write(text)

    def apply(self, p, profiles, cfg):
        self.write_env(p, cfg)
        ok, why = docker_ok() if not self.dry else (True, "dry run")
        self.state["docker"] = why
        if not ok:
            self.note("docker unavailable; stack not started", why)
            return
        running = running_services() if not self.dry else set()
        managed = set(profiles.get("services", {}))
        want = set(p["services"])
        for project in profiles["projects"]:
            start = sorted(s for s in want if s.startswith(project + "/"))
            stop = sorted(s for s in managed & running if s.startswith(project + "/") and s not in want)
            base = compose_args(profiles, project, want)
            if stop:
                names = [s.split("/", 1)[1] for s in stop]
                if not self.dry:
                    run(base + ["stop"] + names)
                self.note(f"stopped {', '.join(stop)}", f"profile {p['profile']}, level {p['level_name']}")
            if not start:
                continue
            names = [s.split("/", 1)[1] for s in start]
            if self.dry:
                self.note(f"would start {', '.join(start)}")
                continue
            run(base + ["pull", "--ignore-buildable", "--quiet"] + names, timeout=3600)
            rc, out = run(base + ["up", "-d", "--no-build"] + names)
            if rc != 0 and p["build_on_device"]:
                self.note(f"building {project} images on the Pi", "no prebuilt image")
                rc, out = run(base + ["up", "-d", "--build"] + names, timeout=7200)
            if rc != 0:
                self.note(f"could not start {', '.join(start)}", out.splitlines()[-1][:200] if out else f"exit {rc}")
            else:
                self.note(f"running {', '.join(start)}")

    def avahi(self, p):
        """mDNS: <host>.local comes from avahi itself; these add service records."""
        recs = []
        hub_console = "hub/console" in p["services"]
        txt = f"<txt-record>profile={p['profile']}</txt-record><txt-record>version={VERSION}</txt-record>"
        if hub_console:
            recs.append(("_spectranode._tcp", 8090, txt + "<txt-record>ui=console</txt-record>"))
            recs.append(("_http._tcp", 8090, "<txt-record>path=/</txt-record>"))
        if p["features"]["toolkit"]:
            if not hub_console:
                recs.append(("_spectranode._tcp", 8081, txt + "<txt-record>ui=toolkit</txt-record>"))
            recs.append(("_http._tcp", 8081, "<txt-record>path=/</txt-record>"))
        body = "".join(f"<service><type>{t}</type><port>{port}</port>{x}</service>" for t, port, x in recs)
        xml = ('<?xml version="1.0" standalone="no"?>\n<!DOCTYPE service-group SYSTEM "avahi-service.dtd">\n'
               f'<service-group><name replace-wildcards="yes">%h SpectraNode</name>{body}</service-group>\n')
        if not self.dry:
            os.makedirs("/etc/avahi/services", exist_ok=True)
            with open("/etc/avahi/services/spectranode.service", "w") as f:
                f.write(xml)  # avahi-daemon picks up changes by itself
        return xml

    def publish(self):
        if self.dry:
            return
        os.makedirs(os.path.dirname(RUN), exist_ok=True)
        with open(RUN + ".tmp", "w") as f:
            json.dump(self.state, f, indent=1)
        os.replace(RUN + ".tmp", RUN)
        if self.bus:
            self.bus.publish("features", self.state)

    def main(self, once=False):
        cfg, path = config.load(self.cfg_path)
        profiles = load_profiles()
        model, mem, arch = board()
        key, why = pick_profile(model, mem, profiles, cfg["features"]["profile"])
        thr = profiles["profiles"][key].get("governor", {})
        gov = Governor(thr)
        p = plan(cfg, profiles, key, mem)
        self.state = {"time": health.now_iso(), "board": model, "mem_mb": mem, "arch": arch, "profile": key,
                      "profile_reason": why, "profiles_file": profiles["_path"], "plan": p, "changes": self.changes,
                      "version": VERSION}
        self.note(f"profile {key}", why)
        for n in p["notes"]:
            self.note(n)
        if cfg["mqtt"]["url"] and not self.dry:
            try:
                from .mqtt import Bus
                self.bus = Bus(cfg, socket.gethostname(), log, client_suffix="-features", status=False)
            except ImportError:
                pass
        self.avahi(p)
        self.apply(p, profiles, cfg)
        self.state["running"] = sorted(running_services()) if not self.dry else []
        self.publish()
        if once:
            print(json.dumps(self.state, indent=2))
            return 0
        smp = Sampler()
        smp.sample()
        mtime = os.path.getmtime(path) if path else 0
        while True:
            time.sleep(20)
            s = smp.sample()
            self.state["sample"] = {k: (round(v, 1) if isinstance(v, float) else v) for k, v in s.items()}
            self.state["time"] = health.now_iso()
            if not cfg["features"]["governor"]:
                self.publish()
                continue
            ch = gov.step(s, time.time())
            new_mtime = os.path.getmtime(path) if path and os.path.exists(path) else mtime
            if ch or new_mtime != mtime:
                if new_mtime != mtime:
                    mtime = new_mtime
                    try:
                        cfg, _ = config.load(self.cfg_path)
                    except config.ConfigError as e:
                        self.note("spectranode.toml has an error; keeping the current plan", str(e))
                        self.publish()
                        continue
                    self.note("spectranode.toml changed; re-planning")
                if ch:
                    self.note(f"governor: level {LEVELS[ch[0]]}", ch[1])
                p = plan(cfg, profiles, key, mem, gov.level)
                self.state["plan"] = p
                self.avahi(p)
                self.apply(p, profiles, cfg)
                self.state["running"] = sorted(running_services())
            self.publish()


def main(argv=None):
    ap = argparse.ArgumentParser(prog="spectranode-features")
    ap.add_argument("--config")
    ap.add_argument("--once", action="store_true", help="plan + apply once, print the state, exit")
    ap.add_argument("--dry-run", action="store_true", help="print the plan for this board; start nothing")
    ap.add_argument("--board", help="pretend: 'model|mem_mb' (with --dry-run), e.g. 'Raspberry Pi 3 Model B Rev 1.2|906'")
    a = ap.parse_args(argv)
    if a.board:
        global board
        m, mem = a.board.split("|")
        board = lambda: (m, int(mem), "aarch64")  # noqa: E731
    m = Manager(a.config, dry=a.dry_run)
    return m.main(once=a.once or a.dry_run)


if __name__ == "__main__":
    sys.exit(main())
