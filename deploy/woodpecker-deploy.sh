#!/bin/sh
# Never trace secrets, including when invoked with sh -x.
set +x
set -eu

deploy() (
    set -eu
    : "${DEPLOY_HOST:?Missing deploy_host}"
    : "${DEPLOY_PORT:?Missing deploy_port}"
    : "${DEPLOY_USER:?Missing deploy_user}"
    : "${DEPLOY_HEALTH_URL:?Missing deploy_health_url}"
    : "${DEPLOY_SSH_KEY:?Missing deploy_ssh_key}"
    : "${DEPLOY_KNOWN_HOSTS:?Missing deploy_known_hosts}"
    case "$DEPLOY_HOST" in -*|*[!a-zA-Z0-9._:-]*) exit 1 ;; esac
    case "$DEPLOY_USER" in -*|*[!a-zA-Z0-9._-]*) exit 1 ;; esac
    case "$DEPLOY_PORT" in *[!0-9]*) exit 1 ;; esac
    [ "$DEPLOY_PORT" -ge 1 ] && [ "$DEPLOY_PORT" -le 65535 ]
    case "$DEPLOY_HEALTH_URL" in http://*|https://*) ;; *) exit 1 ;; esac
    umask 077
    work=$(mktemp -d)
    trap 'rm -rf -- "$work"' EXIT
    trap 'exit 1' HUP INT TERM
    printf '%s\n' "$DEPLOY_SSH_KEY" > "$work/key"
    printf '%s\n' "$DEPLOY_KNOWN_HOSTS" > "$work/known_hosts"
    printf '%s\n' "$DEPLOY_HEALTH_URL" > "$work/health-url"
    unset DEPLOY_SSH_KEY DEPLOY_KNOWN_HOSTS DEPLOY_HEALTH_URL
    ssh-keygen -y -P '' -f "$work/key" > /dev/null
    (cd bin && sha256sum -c radio-linux-armv6.sha256)
    cp bin/radio-linux-armv6 bin/radio-linux-armv6.sha256 "$work/"
    cp deploy/woodpecker-install.sh "$work/"
    tar -cf "$work/release.tar" -C "$work" \
        radio-linux-armv6 radio-linux-armv6.sha256 woodpecker-install.sh health-url
    # The remote command is constant; configuration travels only as private data.
    remote_command=$(cat <<'REMOTE'
set -eu
umask 077
upload=$(mktemp -d)
trap 'rm -rf -- "$upload"' EXIT
trap 'exit 1' HUP INT TERM
tar -xf - -C "$upload" -- radio-linux-armv6 radio-linux-armv6.sha256 woodpecker-install.sh health-url
sudo -n /bin/sh "$upload/woodpecker-install.sh" "$upload"
REMOTE
    )
    ssh -T -F /dev/null -i "$work/key" -p "$DEPLOY_PORT" -l "$DEPLOY_USER" \
        -o BatchMode=yes -o IdentitiesOnly=yes -o IdentityAgent=none \
        -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no \
        -o ForwardAgent=no -o ClearAllForwardings=yes \
        -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$work/known_hosts" \
        -o GlobalKnownHostsFile=/dev/null -o UpdateHostKeys=no \
        -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 \
        -- "$DEPLOY_HOST" "$remote_command" < "$work/release.tar"
)

# Keep hostnames, addresses, configuration and raw SSH errors out of CI logs.
set +e
deploy > /dev/null 2>&1
result=$?
set -e
if [ "$result" -ne 0 ]; then
    printf '%s\n' 'Deployment failed. Check secrets, SSH trust, sudo access, and the service journal privately; rollback is attempted after a failed restart or health check.' >&2
    exit 1
fi
printf '%s\n' 'Radio executable deployed and health check passed.'
