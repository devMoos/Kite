#!/usr/bin/env bash
# Sets up Kite on a fresh Ubuntu server: Docker, a machine image for agents,
# Kite as a service behind Caddy (HTTPS), and the first account.
#
#   sudo KITE_HOST=kite.example.com KITE_VERSION=v0.3.56 \
#        KITE_ADMIN_EMAIL=you@example.com KITE_ADMIN_PASSWORD_FILE=/root/kite-admin-password \
#        bash setup-vm.sh
#
# Run it again to update Kite to another KITE_VERSION; data in /home/kite is kept.
# KITE_APPS_IN_CONTAINER=1 runs apps (MCP servers) in machines, not on the host.
# The kite user is in the docker group, which is root on this host: see docs/CLOUD.md.
set -euo pipefail

: "${KITE_HOST:?set KITE_HOST to the name people open, e.g. kite.example.com}"
: "${KITE_VERSION:?set KITE_VERSION to a release tag, e.g. v0.3.44}"
REPO="${KITE_REPO:-devMoos/kite}"

export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -y -q docker.io caddy git curl ca-certificates python3

id kite >/dev/null 2>&1 || useradd -m -s /bin/bash kite
usermod -aG docker kite
install -d -o kite -g kite -m 700 /home/kite/.kite
install -d -o kite -g kite -m 755 /home/kite/work

arch="$(dpkg --print-architecture)"   # amd64 or arm64
tmp="$(mktemp -d)"
if [ -n "${KITE_BINARY:-}" ]; then
  # a binary that is already on this machine (a build of your own)
  install -m 755 "$KITE_BINARY" /usr/local/bin/kite
else
  base="https://github.com/${REPO}/releases/download/${KITE_VERSION}"
  curl -fsSL -o "$tmp/kite" "$base/kite_${KITE_VERSION}_linux_${arch}"
  curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"
  want="$(grep " kite_${KITE_VERSION}_linux_${arch}\$" "$tmp/checksums.txt" | cut -d' ' -f1)"
  got="$(sha256sum "$tmp/kite" | cut -d' ' -f1)"
  [ -n "$want" ] && [ "$want" = "$got" ] || { echo "checksum mismatch for the Kite binary" >&2; exit 1; }
  install -m 755 "$tmp/kite" /usr/local/bin/kite
fi

# the machine image agents work in
if [ -n "${KITE_BOX_DOCKERFILE:-}" ]; then
  cp "$KITE_BOX_DOCKERFILE" "$tmp/Dockerfile"
else
  curl -fsSL -o "$tmp/Dockerfile" "https://raw.githubusercontent.com/${REPO}/${KITE_VERSION}/scripts/box/Dockerfile"
fi
mkdir "$tmp/box" && mv "$tmp/Dockerfile" "$tmp/box/"
docker build -q -t kite-box "$tmp/box" >/dev/null
rm -rf "$tmp"

if [ ! -f /home/kite/.kite/config.yaml ]; then
  sudo -u kite -H env KITE_HOME=/home/kite/.kite kite config >/dev/null 2>&1 || true
fi
# settings of a server: only the proxy talks to Kite, every session gets a
# machine of its own, and projects live under /home/kite/work. Run again, the
# script sets these keys and leaves the rest of each block as it was.
sudo -u kite -H env KITE_HOME=/home/kite/.kite KITE_APPS_IN_CONTAINER="${KITE_APPS_IN_CONTAINER:-}" python3 - <<'PY'
import os, re
p = "/home/kite/.kite/config.yaml"
s = open(p).read() if os.path.exists(p) else ""
if s and not s.endswith("\n"):
    s += "\n"
def setkeys(name, pairs):
    # only these keys of the block change: anything else set there by hand stays
    global s
    m = re.search(r"(?m)^%s:[ \t]*\n((?:[ \t]+.*\n|\n)*)" % name, s)
    lines = "".join("  %s: %s\n" % kv for kv in pairs)
    if not m:
        s = s.rstrip("\n") + ("\n" if s.strip() else "") + name + ":\n" + lines
        return
    body = m.group(1)
    for k, v in pairs:
        line = "  %s: %s\n" % (k, v)
        # the key's line and the more indented lines under it
        body, n = re.subn(r"(?m)^  %s:.*\n(?:    .*\n|  - .*\n)*" % re.escape(k), lambda _: line, body, count=1)
        if not n:
            body = body.rstrip("\n") + "\n" + line if body.strip() else line
    s = s[:m.start(1)] + body + s[m.end(1):]
setkeys("server", [("addr", "127.0.0.1:7878"), ("rate_per_minute", "600"), ("max_permission", "full"),
                   ("workspace_roots", "[/home/kite/work]"), ("trusted_proxies", '[127.0.0.1, "::1"]')])
setkeys("sandbox", [("isolation", "container"), ("image", "kite-box"), ("memory", "2g"), ("cpus", '"1.5"')])
if os.environ.get("KITE_APPS_IN_CONTAINER") == "1":
    # apps in machines of their own, not as the kite user (docker group) on the host
    setkeys("plugins", [("isolation", "container")])
open(p, "w").write(s)
PY

install -d -m 700 /etc/kite
[ -f /etc/kite/env ] || { umask 077; printf '# KEY=value lines: model provider keys, e.g. KITE_DEEPSEEK_API_KEY=...\n' > /etc/kite/env; }
chmod 600 /etc/kite/env

cat > /etc/systemd/system/kite.service <<UNIT
[Unit]
Description=Kite agent runtime
After=network-online.target docker.service
Wants=network-online.target

[Service]
User=kite
Group=kite
SupplementaryGroups=docker
Environment=KITE_HOME=/home/kite/.kite
EnvironmentFile=/etc/kite/env
WorkingDirectory=/home/kite/work
ExecStart=/usr/local/bin/kite serve
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/caddy/Caddyfile <<CADDY
${KITE_HOST} {
	# a compressed event stream is held back until it ends, and the dashboard
	# would show no progress: streams go through as they are
	@pages not header Accept *text/event-stream*
	encode @pages zstd gzip
	header Strict-Transport-Security "max-age=31536000"
	reverse_proxy 127.0.0.1:7878 {
		flush_interval -1
	}
}
CADDY

# Machines of agents must not reach the cloud's metadata service (it hands
# out the VM's identity) or the platform's agent endpoints. Name lookups go
# to the same platform address over UDP and stay open.
cat > /etc/systemd/system/kite-firewall.service <<'UNIT'
[Unit]
Description=Keep the machines of Kite's agents away from the cloud's metadata service
After=docker.service
Requires=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'iptables -C DOCKER-USER -d 169.254.169.254 -j REJECT 2>/dev/null || iptables -I DOCKER-USER -d 169.254.169.254 -j REJECT; iptables -C DOCKER-USER -p tcp -d 168.63.129.16 -j REJECT 2>/dev/null || iptables -I DOCKER-USER -p tcp -d 168.63.129.16 -j REJECT'

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable -q docker caddy kite kite-firewall
systemctl restart kite-firewall

# The account is made before the server first starts: a server that starts
# with no key at all makes one for itself, and that key has no owner here.
if [ -n "${KITE_ADMIN_EMAIL:-}" ] && [ -n "${KITE_ADMIN_PASSWORD_FILE:-}" ] && [ -f "$KITE_ADMIN_PASSWORD_FILE" ]; then
  if ! sudo -u kite -H env KITE_HOME=/home/kite/.kite kite users list | grep -q "^${KITE_ADMIN_EMAIL} "; then
    KITE_NEW_PASSWORD="$(cat "$KITE_ADMIN_PASSWORD_FILE")" \
      sudo -u kite -H --preserve-env=KITE_NEW_PASSWORD env KITE_HOME=/home/kite/.kite kite users add "$KITE_ADMIN_EMAIL" --role admin --password-env KITE_NEW_PASSWORD
  fi
  shred -u "$KITE_ADMIN_PASSWORD_FILE" 2>/dev/null || rm -f "$KITE_ADMIN_PASSWORD_FILE"
fi

systemctl restart kite
systemctl reload caddy || systemctl restart caddy

for i in $(seq 1 30); do curl -fsS http://127.0.0.1:7878/api/health && break; sleep 1; done
echo
echo "Kite ${KITE_VERSION} runs at https://${KITE_HOST}"
