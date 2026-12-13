"""Node names like brave-falcon-4821.

Used as the hostname, the mDNS name (<name>.local) and, later, a public
subdomain. Words come from pi/names/{adjectives,nouns}.txt (curated,
family-friendly). The name is made once, on the first boot with
node.name = "auto", and kept in /var/lib/spectranode/name.
"""

import os
import re
import secrets

WORD = re.compile(r"^[a-z]{3,8}$")
NAME = re.compile(r"^[a-z]{3,8}-[a-z]{3,8}-[1-9][0-9]{3}$")
DIRS = [os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "names"), "/opt/spectranode/pi/names"]


def words(kind, dirs=None):
    for d in dirs or DIRS:
        p = os.path.join(d, f"{kind}.txt")
        if os.path.exists(p):
            with open(p) as f:
                out = [w.strip() for w in f if w.strip() and not w.startswith("#")]
            bad = [w for w in out if not WORD.match(w)]
            if bad:
                raise ValueError(f"{p}: not a-z, 3-8 letters: {bad[:3]}")
            return out
    raise FileNotFoundError(f"no {kind}.txt in {dirs or DIRS}")


def generate(rng=secrets.SystemRandom()):
    a, n = words("adjectives"), words("nouns")
    return f"{rng.choice(a)}-{rng.choice(n)}-{rng.randint(1000, 9999)}"


def is_generated(name):
    return bool(NAME.match(name or ""))


def get_or_make(state_path):
    """The stored name, or a new one saved to state_path."""
    try:
        with open(state_path) as f:
            name = f.read().strip()
        if is_generated(name):
            return name, False
    except OSError:
        pass
    name = generate()
    os.makedirs(os.path.dirname(state_path), exist_ok=True)
    with open(state_path, "w") as f:
        f.write(name + "\n")
    return name, True
