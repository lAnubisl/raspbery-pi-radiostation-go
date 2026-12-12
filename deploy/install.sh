#!/bin/sh
# Run as root: sh install.sh /absolute/path/to/staging-directory
# Stage must contain radio-linux-armv6, radio-web.service, radio.env.example, music/.
set -eu
test "$(id -u)" -eq 0 || { echo 'Run with sudo.' >&2; exit 1; }
stage=$(readlink -f "${1:?staging directory required}")
test -f "$stage/radio-linux-armv6"
test -f "$stage/radio-web.service"
test -f "$stage/radio.env.example"
test -d "$stage/music"
if ! getent passwd radio >/dev/null; then
    useradd --system --user-group --no-create-home --shell /usr/sbin/nologin radio
fi
install -d -o root -g root -m 0755 /opt/radio /etc/radio
install -d -o radio -g radio -m 0750 /var/lib/radio /var/lib/radio/media
for file in "$stage"/music/*.mp3 "$stage"/music/*.MP3; do
    test -f "$file" || continue
    name=$(basename "$file")
    # Seed missing tracks only; upgrades preserve existing application state.
    test ! -e "/var/lib/radio/media/$name" || continue
    # Use a unique temporary file and publish without replacing an existing track.
    temporary=$(mktemp /var/lib/radio/media/.radio-install-XXXXXX)
    trap 'rm -f -- "$temporary"' EXIT HUP INT TERM
    install -o radio -g radio -m 0640 "$file" "$temporary"
    if ! ln -- "$temporary" "/var/lib/radio/media/$name"; then
        test -e "/var/lib/radio/media/$name" || exit 1
    fi
    rm -f -- "$temporary"
    trap - EXIT HUP INT TERM
done
if test ! -f /etc/radio/radio.env; then
    install -o root -g radio -m 0640 "$stage/radio.env.example" /etc/radio/radio.env
fi
# Preserve administrator configuration while enforcing its ownership and mode.
chown root:radio /etc/radio/radio.env
chmod 0640 /etc/radio/radio.env
if test -f /opt/radio/radio; then
    cp -p /opt/radio/radio /opt/radio/radio.previous
fi
install -o root -g root -m 0755 "$stage/radio-linux-armv6" /opt/radio/radio.new
mv /opt/radio/radio.new /opt/radio/radio
install -o root -g root -m 0644 "$stage/radio-web.service" /etc/systemd/system/radio-web.service
systemd-analyze verify /etc/systemd/system/radio-web.service
systemctl daemon-reload
systemctl enable radio-web.service
systemctl restart radio-web.service
echo 'Installed radio-web.service. Check /health and journalctl -u radio-web.service.'
