#!/bin/sh
# Update an existing installation without replacing its unit, settings, or media.
set -eu
[ "$(id -u)" -eq 0 ]
upload=$(readlink -f "${1:?release directory required}")
binary=/opt/radio/radio
service=radio-web.service
[ -f "$binary" ] && [ ! -L "$binary" ]
[ -f /etc/radio/radio.env ]
[ "$(uname -m)" = armv6l ]
command -v curl > /dev/null
command -v flock > /dev/null
exec 9>/run/lock/radio-deploy.lock
flock -n 9
cd "$upload"
sha256sum -c radio-linux-armv6.sha256
health_url=$(cat health-url)
case "$health_url" in http://*|https://*) ;; *) exit 1 ;; esac
owner=$(stat -c %u "$binary")
group=$(stat -c %g "$binary")
mode=$(stat -c %a "$binary")
stage=$(mktemp -d /opt/radio/.deploy.XXXXXXXX)
replaced=no
complete=no
cleanup() {
    result=$?
    trap - EXIT HUP INT TERM
    if [ "$replaced" = yes ] && [ "$complete" != yes ]; then
        # Restore via a rename on the executable's filesystem, then restart.
        if cp -p "$stage/previous" "$stage/restore" && mv -fT "$stage/restore" "$binary"; then
            systemctl restart "$service" || true
        fi
        result=1
    fi
    rm -rf -- "$stage"
    exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
cp -p "$binary" "$stage/previous"
install -o "$owner" -g "$group" -m "$mode" radio-linux-armv6 "$stage/radio"
# Retain a protected backup for manual recovery after a successful deployment.
cp -p "$stage/previous" "$stage/backup"
mv -fT "$stage/backup" /opt/radio/radio.previous
replaced=yes
mv -fT "$stage/radio" "$binary"
systemctl restart "$service"
attempt=0
while [ "$attempt" -lt 120 ]; do
    if systemctl is-active --quiet "$service" && \
        curl --fail --silent --show-error --max-time 3 -- "$health_url" > "$stage/health" && \
        grep -Eq '"status"[[:space:]]*:[[:space:]]*"ready"' "$stage/health"; then
        complete=yes
        exit 0
    fi
    attempt=$((attempt + 1))
    sleep 2
done
exit 1
