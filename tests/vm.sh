#!/bin/sh
set -eu

binary=${VPSETUPER_BINARY:-/usr/local/bin/vpsetuper}
state=/var/lib/vpsetuper-vm-test
hostname=vpsetuper-vm.example.test
image=alpine:3.22
fixture=vpsetuper-vm-fixture
marker=vpsetuper-volume-data

export LC_ALL=C
unset SUDO_USER SUDO_UID

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

package_version() {
    dpkg-query -W -f='${db:Status-Status} ${Version}\n' "$1" 2>/dev/null |
        awk '$1 == "installed" { print $2 }'
}

require_package() {
    [ -n "$(package_version "$1")" ] || fail "Package $1 is missing"
}

local_docker() {
    docker --config "$state/docker-config" --host unix:///var/run/docker.sock "$@"
}

setup_vps() {
    printf '%s\n' "$hostname" | "$binary"
}

create_fixture() {
    local_docker pull "$image"
    local_docker volume create "$fixture"
    local_docker run --rm -v "$fixture:/data" "$image" sh -c 'printf "%s\n" "$1" > /data/marker' sh "$marker"
    local_docker create --name "$fixture" -v "$fixture:/data" "$image" cat /data/marker
}

record_tools_fixture() {
    package_version cron >"$state/cron-version"
    package_version make >"$state/make-version"
    crontab -l >"$state/crontab-before" 2>/dev/null || :
    printf '\n%s\n' '0 0 31 2 * /bin/true' >>"$state/crontab-before"
    crontab "$state/crontab-before"
    crontab -l >"$state/crontab-before"
}

check_result() {
    [ "$(uname -n)" = "$hostname" ] || fail "Unexpected running hostname"
    [ "$(cat /etc/hostname)" = "$hostname" ] || fail "Unexpected static hostname"
    for name in "$hostname" "${hostname%%.*}"; do
        getent ahostsv4 "$name" | awk '$1 == "127.0.1.1" { found = 1 } END { exit !found }' ||
            fail "$name does not resolve to 127.0.1.1"
    done

    env -i HOME=/root USER=root LOGNAME=root PATH=/usr/bin:/bin TERM=xterm-256color zsh -ic '
        prompt=$(print -nP -- "$PROMPT")
        [[ $ZSH_THEME == alanpeabody && -r $ZSH/themes/alanpeabody.zsh-theme ]] &&
        [[ $PATH == "$HOME/bin:$HOME/.local/bin:/usr/local/bin:"* ]] &&
        [[ $prompt == *"$(printf "\033[35m")"*"$(printf "\033[34m")"* ]]
    ' </dev/null || fail "Unexpected Zsh theme, prompt colors or PATH"

    require_package cron
    require_package make
    systemctl is-active --quiet cron.service
    make --version >/dev/null
    [ "$(package_version cron)" = "$(cat "$state/cron-version")" ] || fail "Cron version changed"
    [ "$(package_version make)" = "$(cat "$state/make-version")" ] || fail "Make version changed"
    crontab -l >"$state/crontab-current"
    cmp "$state/crontab-before" "$state/crontab-current"

    for package in docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; do
        require_package "$package"
    done
    [ -z "$(package_version docker.io)" ] || fail "The distribution Docker package is still installed"
    systemctl is-enabled --quiet docker.service
    systemctl is-active --quiet docker.service
    local_docker version
    local_docker image inspect "$image" >/dev/null
    [ "$(local_docker start --attach "$fixture")" = "$marker" ] || fail "Docker volume data changed"

    local_docker compose -p vpsetuper-vm -f "$state/compose.yml" run --rm --no-deps probe
    local_docker compose -p vpsetuper-vm -f "$state/compose.yml" down
}

[ "$#" -eq 1 ] || fail "Usage: sh tests/vm.sh clean|distro|after-reboot"
[ "$(id -u)" -eq 0 ] || fail "Run as root in a disposable Linux VM"
systemd-detect-virt --vm --quiet || fail "Run in a disposable Linux VM"
systemctl show --property=Version --value >/dev/null

case "$1" in
    clean|distro)
        [ -x "$binary" ] || fail "Missing executable $binary"
        [ ! -e "$state" ] || fail "Use a fresh VM snapshot for each installation scenario"
        for package in docker.io docker-ce docker-ce-cli containerd.io docker-compose-plugin; do
            [ -z "$(package_version "$package")" ] || fail "Remove $package by restoring a fresh VM snapshot"
        done

        umask 077
        mkdir "$state" "$state/docker-config"
        umask 022
        cat /proc/sys/kernel/random/boot_id >"$state/boot-id"
        cat >"$state/compose.yml" <<EOF
services:
  probe:
    image: $image
    command: ["true"]
EOF

        if [ "$1" = distro ]; then
            apt-get update
            DEBIAN_FRONTEND=noninteractive apt-get install -y cron make docker.io
            systemctl enable --now cron.service
            systemctl enable --now docker.service
            record_tools_fixture
            create_fixture
        fi

        setup_vps
        if [ "$1" = clean ]; then
            record_tools_fixture
            create_fixture
        fi
        check_result
        setup_vps
        check_result
        printf '%s\n' "Installation checks passed. Reboot and run sh tests/vm.sh after-reboot."
        ;;
    after-reboot)
        [ -f "$state/boot-id" ] || fail "Run clean or distro before rebooting"
        [ "$(cat /proc/sys/kernel/random/boot_id)" != "$(cat "$state/boot-id")" ] ||
            fail "Reboot the VM before running after-reboot"
        check_result
        printf '%s\n' "Post-reboot checks passed."
        ;;
    *) fail "Usage: sh tests/vm.sh clean|distro|after-reboot" ;;
esac
