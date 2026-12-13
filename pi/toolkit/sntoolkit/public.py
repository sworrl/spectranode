"""Public subdomain registration: a hook, not wired to anything yet.

The domain is not decided (spectranode.com is not ours). When it is, this
is where a node asks the registrar/DNS API for <name>.<domain> pointing at
its tunnel or public address. Until then register() only reports that it
is not configured, so nothing leaves the node.

spectranode.toml:
  [public]
  register = false      # ask for <subdomain>.<domain> at boot
  domain = ""           # undecided
  subdomain = ""        # blank = the node name (brave-falcon-4821)
"""


def register(name, cfg, log=print):
    p = cfg["public"]
    if not p["register"]:
        return "public name: off"
    sub = p["subdomain"] or name
    if not p["domain"]:
        msg = f"public name: register = true but no domain set; {sub} not registered"
        log(msg)
        return msg
    # Stub. The real call goes here once the domain and its API are chosen.
    msg = f"public name: {sub}.{p['domain']} not registered (registration is not implemented yet)"
    log(msg)
    return msg
