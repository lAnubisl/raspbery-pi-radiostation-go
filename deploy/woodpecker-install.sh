#!/bin/sh
# Update an existing installation without replacing its unit, settings, or media.
set +x
set -eu
exec 3>&1
exec > /dev/null 2>&1
log() { printf '%s\n' "$1" >&3; }
step='checking target prerequisites (root, existing installation, ARMv6, curl and flock)'
trap 'result=$?; if [ "$result" -ne 0 ]; then log "Installer failed while $step (exit $result)."; fi' EXIT
log 'Checking target prerequisites.'
[ "$(id -u)" -eq 0 ]
upload=$(readlink -f "${1:?release directory required}")
binary=/opt/radio/radio
service=radio-web.service
[ -f "$binary" ] && [ ! -L "$binary" ]
[ -f /etc/radio/radio.env ]
[ "$(uname -m)" = armv6l ]
command -v curl > /dev/null
command -v flock > /dev/null
step='acquiring the deployment lock'
log 'Acquiring deployment lock.'
exec 9>/run/lock/radio-deploy.lock
flock -n 9
step='verifying the uploaded checksum and health URL'
log 'Verifying uploaded release.'
cd "$upload"
sha256sum -c radio-linux-armv6.sha256
health_url=$(cat health-url)
case "$health_url" in http://*|https://*) ;; *) exit 1 ;; esac
step='preparing staging directory and preserving executable permissions'
log 'Preparing atomic installation.'
owner=$(stat -c %u "$binary")
group=$(stat -c %g "$binary")
mode=$(stat -c %a "$binary")
stage=$(mktemp -d /opt/radio/.deploy.XXXXXXXX)
replaced=no
complete=no
cleanup() {
    result=$?
    trap - EXIT HUP INT TERM
    if [ "$result" -ne 0 ]; then
        log "Installer failed while $step (exit $result)."
    fi
    if [ "$replaced" = yes ] && [ "$complete" != yes ]; then
        log 'Attempting rollback to previous executable.'
        # Restore via a rename on the executable's filesystem, then restart.
        if cp -p "$stage/previous" "$stage/restore" && mv -fT "$stage/restore" "$binary"; then
            if systemctl restart "$service"; then
                log 'Rollback executable restored; service restart succeeded.'
            else
                log 'Rollback executable restored, but service restart failed; inspect the service journal privately.'
            fi
        else
            log 'Rollback could not restore the executable; manual recovery required.'
        fi
        result=1
    fi
    rm -rf -- "$stage"
    exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
step='staging the executable and saving the previous version'
cp -p "$binary" "$stage/previous"
install -o "$owner" -g "$group" -m "$mode" radio-linux-armv6 "$stage/radio"
# Retain a protected backup for manual recovery after a successful deployment.
cp -p "$stage/previous" "$stage/backup"
mv -fT "$stage/backup" /opt/radio/radio.previous
replaced=yes
step='replacing the executable'
mv -fT "$stage/radio" "$binary"
step='restarting radio-web.service'
log 'Executable installed; restarting radio-web.service.'
systemctl restart "$service"
step='waiting for an active service and ready health response'
log 'Waiting for service readiness (120 attempts, 2-second delay, 3-second request timeout).'
attempt=0
while [ "$attempt" -lt 120 ]; do
    if systemctl is-active --quiet "$service" && \
        curl --fail --silent --show-error --max-time 3 -- "$health_url" > "$stage/health" && \
        grep -Eq '"status"[[:space:]]*:[[:space:]]*"ready"' "$stage/health"; then
        complete=yes
        log 'Service is active and health endpoint reports ready.'
        exit 0
    fi
    attempt=$((attempt + 1))
    if [ "$attempt" -eq 1 ] || [ $((attempt % 10)) -eq 0 ]; then
        if systemctl is-active --quiet "$service"; then
            log "Readiness attempt $attempt/120: service active; health request failed or response is not ready."
        else
            log "Readiness attempt $attempt/120: service is not active."
        fi
    fi
    sleep 2
done
exit 1
