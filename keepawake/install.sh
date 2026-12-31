#!/bin/sh
# Installs keepawake for the current user, or updates it. No root needed.
# To remove it:
#   systemctl --user disable --now keepawake
#   rm ~/.local/bin/keepawake ~/.config/keepawake.env ~/.config/systemd/user/keepawake.service
set -eu
cd "$(dirname "$0")/.."

env_file="$HOME/.config/keepawake.env"
if [ ! -e "$env_file" ]; then
	key=$(grep '^API_KEY=' .env) || { echo "No API_KEY in .env" >&2; exit 1; }
	(umask 077 && printf '%s\n' "$key" >"$env_file")
fi
mkdir -p "$HOME/.local/bin" "$HOME/.config/systemd/user"
go build -o "$HOME/.local/bin/keepawake" ./keepawake
cp keepawake/keepawake.service "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
systemctl --user enable keepawake
systemctl --user restart keepawake
systemctl --user --no-pager status keepawake
