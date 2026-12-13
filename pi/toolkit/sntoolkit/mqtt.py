"""MQTT with the same conventions as internal/bus (Go): topics under
<prefix>/node/<name>/, a retained status of online/offline kept by the
last will, JSON payloads. Works with paho-mqtt 1.6 (Bookworm's
python3-paho-mqtt) and 2.x."""

import json
import threading
import urllib.parse


class Bus:
    def __init__(self, cfg, node, log=print, client_suffix="", status=True):
        """status=False: a second client for the same node (the feature
        manager) that must not own the node's online/offline status."""
        import paho.mqtt.client as mqtt
        m = cfg["mqtt"]
        self.log = log
        self.base = f"{m['prefix']}/node/{node}"
        self.connected = threading.Event()
        u = urllib.parse.urlparse(m["url"])
        tls = u.scheme in ("ssl", "mqtts", "tls")
        self.host, self.port = u.hostname, u.port or (8883 if tls else 1883)
        cid = f"spectranode-node/{node}{client_suffix}"
        self.status = status
        try:
            self.c = mqtt.Client(mqtt.CallbackAPIVersion.VERSION1, client_id=cid, clean_session=True)
        except AttributeError:  # paho 1.x
            self.c = mqtt.Client(client_id=cid, clean_session=True)
        if m["username"]:
            self.c.username_pw_set(m["username"], m["password"] or None)
        if tls:
            self.c.tls_set()
        if status:
            self.c.will_set(self.topic("status"), "offline", qos=1, retain=True)
        self.c.on_connect = self._on_connect
        self.c.on_disconnect = lambda c, u, rc: (self.connected.clear(), rc and log(f"mqtt: disconnected rc={rc}"))
        self.c.reconnect_delay_set(1, 30)
        self.c.connect_async(self.host, self.port, keepalive=30)
        self.c.loop_start()

    def _on_connect(self, c, userdata, flags, rc):
        if rc == 0:
            self.log(f"mqtt: connected to {self.host}:{self.port}, publishing under {self.base}/")
            if self.status:
                c.publish(self.topic("status"), "online", qos=1, retain=True)
            self.connected.set()
        else:
            self.log(f"mqtt: connect refused rc={rc}")

    def topic(self, *parts):
        return "/".join((self.base,) + parts)

    def publish(self, sub, obj, retain=True):
        payload = obj if isinstance(obj, (str, bytes)) else json.dumps(obj, separators=(",", ":"))
        self.c.publish(self.topic(sub), payload, qos=1 if retain else 0, retain=retain)

    def close(self):
        if self.status:
            try:
                self.c.publish(self.topic("status"), "offline", qos=1, retain=True).wait_for_publish(2)
            except Exception:
                pass
        self.c.loop_stop()
        self.c.disconnect()
