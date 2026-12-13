# Woodpecker CI and deployment

The root `.woodpecker.yaml` follows the pipeline structure used by the neighboring
Go services: containerized builds, an ARMv6 executable, and SSH credentials supplied
through Woodpecker secrets. Workflow syntax reference:
[Woodpecker workflow syntax](https://woodpecker-ci.org/docs/usage/workflow-syntax).

## Existing service layout

Read-only inspection confirmed an enabled, active `radio-web.service` on an ARMv6 Linux
device with a healthy local `/health` endpoint and no systemd drop-ins. Its layout is:

| Item | Location or setting | Ownership and mode |
| --- | --- | --- |
| Executable | `/opt/radio/radio` | `root:root`, `0755` |
| Working directory | `/opt/radio` | Service working directory |
| Unit | `/etc/systemd/system/radio-web.service` | Managed by the administrator |
| Environment file | `/etc/radio/radio.env` | `root:radio`, `0640` |
| State directory | `/var/lib/radio` | `radio:radio`, `0750` |
| Music directory | `/var/lib/radio/media` | `radio:radio`, `0750` |
| Runtime identity | `radio:radio` | Unprivileged service account |
| Logs | systemd journal | `journalctl -u radio-web.service` |

The environment file defines `RADIO_MUSIC_DIR`, `RADIO_LISTEN_ADDR`, `RADIO_WEB_PORT`,
`RADIO_PLAYLIST_MODE`, `RADIO_MAX_LISTENERS`, `RADIO_WRITE_TIMEOUT`, and `RADIO_LOG_LEVEL`.
The inspected service uses sequential playback, a five-listener limit, a five-second
write timeout, and info logging. Hostnames, literal addresses, credentials, and media
names are intentionally omitted from the repository.

The unit uses `StateDirectory=radio`, `ProtectSystem=strict`, `ProtectHome=true`,
`PrivateTmp=true`, `NoNewPrivileges=true`, and `UMask=0077`. Restart settings are
`Restart=on-failure`, `RestartSec=5s`, and `TimeoutStopSec=5s`, with SIGTERM for shutdown.
The deployed environment remains authoritative; CI does not rewrite it.

## Pipeline behavior

1. On pushes, pull requests, and manual runs, build a static Linux ARMv6 executable
   with `CGO_ENABLED=0`, `GOARCH=arm`, and `GOARM=6`, then generate its SHA-256 checksum.
   The pipeline does not run tests or vet.
2. After successful builds, deploy only for pushes or manual runs on `main`.
   Pull requests do not execute the deployment step.

`concurrency: 1` serializes pipeline runs. A remote `flock` also prevents overlapping
installations on the device. Configure deployment secrets so they are unavailable to
untrusted pull requests in Woodpecker.

## Required Woodpecker secrets

Create these secrets in the radio repository's Woodpecker settings; do not put their
values in Git:

| Secret | Purpose |
| --- | --- |
| `deploy_host` | SSH destination address or hostname reachable from the agent |
| `deploy_port` | SSH port |
| `deploy_user` | SSH login with permission to run the installer through noninteractive sudo |
| `deploy_ssh_key` | Passphrase-free private deployment key authorized on the target |
| `deploy_known_hosts` | Previously verified OpenSSH known-hosts entry for the destination; use `[host]:port` for a nonstandard port |
| `deploy_health_url` | Radio `/health` URL reachable from the deployment target itself, using the configured service port |

Host verification is strict. The script does not use `ssh-keyscan` to implicitly trust
an unknown host and does not forward the SSH agent. It writes the key and known-hosts
entries into private temporary files and disables shell tracing. Raw deployment output
is suppressed to keep connection details out of CI logs. Fixed progress messages
identify configuration validation, key validation, checksums, packaging, SSH connection,
remote extraction, sudo, installation, service restart, and readiness. Failures report
the current operation and exit code; readiness reports the first and every tenth
failed attempt, and rollback reports restoration and restart outcomes. No secret values,
raw SSH errors, health responses, or journal contents are printed. On failure, inspect
server state and the journal through an authorized administrative connection.

The target must already have the radio service installed, a supported MP3 library,
`curl`, `sha256sum`, `flock`, standard GNU file utilities, and systemd. The SSH login
must support `sudo -n /bin/sh <uploaded-installer> <release-directory>`. This executes
repository-controlled installation code as root; use a deployment account appropriate
for that access. The inspected host supports noninteractive sudo and has the required
tools. CI secrets and Woodpecker repository activation are separate setup steps.

## Update and recovery

`deploy/woodpecker-deploy.sh` verifies the artifact checksum, packages the executable,
checksum, remote installer, and health URL, and transfers the archive through SSH.
The remote command is constant: secret values are passed as data rather than interpolated
into shell source. Temporary files are removed on exit.

`deploy/woodpecker-install.sh` requires an existing ARMv6 installation. It verifies the
checksum again, locks deployment, and creates a staging directory on the executable's
filesystem. It preserves the executable's owner, group, and permissions, saves the old
executable as `/opt/radio/radio.previous`, atomically replaces the executable, and restarts
`radio-web.service`. It leaves the systemd unit, environment file, and music untouched.
Use `deploy/install.sh` separately for initial provisioning or deliberate unit updates.

Health checking allows 120 attempts with two-second delays and a three-second timeout
per request, so large libraries have time to scan. Success requires an active unit and
a health response containing `"status":"ready"`. A failed restart or exhausted health
check triggers restoration of the previous executable and another restart. Rollback is
best effort; abrupt power loss or SIGKILL can prevent cleanup, and a rollback restart
can itself fail. The pipeline reports failure even if restoration succeeds.

A successful deployment keeps `/opt/radio/radio.previous` for manual recovery. A restart
interrupts listener connections and resets the playback queue. Automatic listener
reconnection depends on the player.

The pipeline and scripts can be reviewed and staged without executing deployment.
They do not provision Woodpecker secrets or alter the remote host until the deployment
step runs.
