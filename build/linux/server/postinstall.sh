#!/bin/sh
# vibechat-server postinstall: the system user and its private data folder, then the units. The server itself starts
# once a host token exists (ConditionPathExists in the unit).
set -e
if ! getent passwd vibechat >/dev/null; then
	adduser --system --group --home /var/lib/vibechat --shell /usr/sbin/nologin vibechat
fi
mkdir -p /var/lib/vibechat
chown vibechat:vibechat /var/lib/vibechat
chmod 0700 /var/lib/vibechat
# Pi provider keys: one 0600 file per key, read once at start (docs/operations/hardening.md).
mkdir -p /etc/vibechat/credentials
chown root:vibechat /etc/vibechat/credentials
chmod 0750 /etc/vibechat/credentials
# The pinned Go toolchain for Go templ projects (/opt/vibechat/go; a no-op when it is current). It needs
# dl.google.com in the egress allowlist; without it the server runs and `vibechat-server doctor` says what is missing.
if [ -x /usr/bin/vibechat-server ]; then
	timeout 900 /usr/bin/vibechat-server ensure-go || echo "vibechat-server: Go for templ projects is not installed (run: vibechat-server ensure-go)" >&2
	# A previous official install of the pinned Rust (ADR 0005): refresh it to this package's pin. A first-time
	# lazy install in the data folder is left to the next Cargo project.
	if [ -x /opt/vibechat/rust/bin/rustc ] || [ -d /opt/vibechat/rust ]; then
		timeout 900 /usr/bin/vibechat-server ensure-rust || echo "vibechat-server: Rust was not updated (run: sudo vibechat-server ensure-rust)" >&2
	fi
fi
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
	systemctl enable vibechat-server.service vibechat-update.timer vibechat-update-now.path >/dev/null 2>&1 || true
	systemctl start vibechat-update.timer vibechat-update-now.path >/dev/null 2>&1 || true
	# A new version (vibechat-update) replaces the binary under the running server: restart it; a first install
	# without a token stays stopped.
	if systemctl is-active --quiet vibechat-server.service; then
		systemctl restart vibechat-server.service || true
	else
		systemctl start vibechat-server.service >/dev/null 2>&1 || true
	fi
fi
exit 0
