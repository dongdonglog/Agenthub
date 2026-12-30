"""Render a private ephemeral config for the optional SearXNG service."""
import json
import os
from pathlib import Path
import secrets
from urllib.parse import urlsplit

settings = Path("/bootstrap/settings.yml").read_text()
proxy = os.environ.pop("SEARXNG_OUTBOUND_PROXY", "")
if proxy:
    try:
        url = urlsplit(proxy)
        valid = (url.scheme in ("http", "https", "socks5") and url.hostname and url.port
                 and not url.query and not url.fragment and url.path in ("", "/"))
    except ValueError:
        valid = False
    if not valid:
        raise SystemExit("Invalid SEARXNG_OUTBOUND_PROXY")
    # Keep the value JSON-quoted, even when credentials contain YAML punctuation.
    settings += "\n  proxies: " + json.dumps({"all://": [proxy]}) + "\n"
os.environ["SEARXNG_SECRET"] = secrets.token_hex(32)
path = Path("/etc/searxng/settings.yml")
path.write_text(settings)
path.chmod(0o600)
os.execv("/usr/local/searxng/entrypoint.sh", ["entrypoint.sh"])
