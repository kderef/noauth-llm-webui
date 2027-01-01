#!/bin/sh
# Tests and builds the app here, then installs it on the NAS over SSH.
# Asks for your NAS password once, because Docker needs root there.
# The settings on the NAS are replaced by nas/.env; chats (data/) are not touched.
#   ./nas/deploy.sh
#   NAS_HOST=other NAS_DIR=/volume2/docker/chat ./nas/deploy.sh
set -eu
cd "$(dirname "$0")"
host=${NAS_HOST:-nas}
dir=${NAS_DIR:-/volume1/docker/simple-llm-interface}

[ -f .env ] || { echo "nas/.env is missing, see .env.example" >&2; exit 1; }
docker compose -f docker-compose.yml --env-file .env config -q
ssh "$host" "test -d '$dir/data'" || { echo "Can't reach $host, or $dir/data doesn't exist there" >&2; exit 1; }

(cd .. && go test ./... && cd src && go test ./...)
./build.sh

echo "Copying to $host..."
# Into a separate folder first, so a broken connection can't leave half an update.
tar -cf - docker-compose.yml settings.yml .env images.tar.gz |
	ssh "$host" "umask 077 && rm -rf '$dir/.new' && mkdir '$dir/.new' && tar -xf - -C '$dir/.new'"

# Runs as root on the NAS. No single quotes in here.
update='
set -eu
cd "$1"
PATH=$PATH:/usr/local/bin
images="simple-llm-interface:arm64 simple-llm-interface-caddy:arm64"
old=$(docker image inspect -f "{{.Id}}" $images 2>/dev/null) || true
docker load -i .new/images.tar.gz
rm .new/images.tar.gz
searxng=
cmp -s .new/settings.yml settings.yml || searxng=changed
owner=$(stat -c %u:%g data)
chown "$owner" .new/* .new/.env
chmod 644 .new/settings.yml # SearXNG runs as another user
mv -f .new/docker-compose.yml .new/settings.yml .new/.env .
rmdir .new
docker compose up -d
[ -z "$searxng" ] || docker compose up -d --force-recreate --no-deps searxng
new=$(docker image inspect -f "{{.Id}}" $images)
for id in $old; do
	case $new in *$id*) ;; *) docker rmi "$id" >/dev/null || true ;; esac
done
sleep 3
docker compose ps
'
ssh -t "$host" "sudo sh -c '$update' update '$dir'"

port=$(sed -n 's/^PORT=//p' .env)
address=$(ssh -G "$host" | sed -n 's/^hostname //p')
curl -fsS -m 10 --retry 5 --retry-connrefused -o /dev/null "http://$address:${port:-6969}/healthz"
echo "The app answers at http://$address:${port:-6969}"
