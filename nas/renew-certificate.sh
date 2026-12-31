#!/bin/sh
# Runs on the NAS as root, once a day: gives DSM the certificate that Caddy renewed.
# Paste it into DSM's Task Scheduler (see ../README.md) rather than running a file
# from the shared folder, which others could change.
# The certificate must have been imported in DSM by hand once.
# With the argument "force" it also installs a certificate that DSM already has.
set -eu
umask 077
PATH=$PATH:/usr/local/bin:/usr/syno/bin

domain=chat.example.com
volume=simple-llm-interface_caddy-data
stores="/usr/syno/etc/certificate /usr/local/etc/certificate"
port=443

fail() { echo "ERROR: $*" >&2; exit 1; }
print() { openssl x509 -noout -fingerprint -sha256; }
served() {
	echo | timeout 10 openssl s_client -connect "localhost:$port" -servername "$domain" 2>/dev/null |
		print 2>/dev/null || true
}
matches() { openssl x509 -noout -checkhost "$domain" -in "$1" 2>/dev/null | grep -q "does match"; }

# Any issuer: Caddy may switch to another one than Let's Encrypt.
caddy=$(docker volume inspect -f '{{.Mountpoint}}' "$volume") || fail "Caddy's volume $volume was not found"
source=$(ls -t "$caddy"/caddy/certificates/*/"$domain/$domain.crt" 2>/dev/null | head -n 1)
[ -n "$source" ] || fail "Caddy has no certificate for $domain"

# Work on a copy, so that Caddy can't replace it halfway.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$source" "$work/cert"
cp "${source%.crt}.key" "$work/key"

matches "$work/cert" || fail "Caddy's certificate is not for $domain"
[ "$(openssl x509 -noout -pubkey -in "$work/cert")" = "$(openssl pkey -pubout -in "$work/key")" ] ||
	fail "Caddy's certificate and key don't belong together"
openssl x509 -noout -checkend 1209600 -in "$work/cert" >/dev/null ||
	soon="Caddy's certificate ends within 14 days, so renewing it seems to fail: see the log of the caddy container"

new=$(print <"$work/cert")
if [ "$(served)" = "$new" ] && [ "${1:-}" != force ]; then
	[ -z "${soon:-}" ] || fail "$soon"
	echo "DSM already uses the newest certificate."
	exit 0
fi

# Replace it wherever DSM keeps a copy: its archive and the reverse proxy's folder.
find $stores -name cert.pem 2>/dev/null >"$work/all" || true
while read -r file; do
	if matches "$file"; then dirname "$file"; fi
done <"$work/all" >"$work/dirs"
[ -s "$work/dirs" ] || fail "DSM has no certificate for $domain: import it by hand once"

# cat keeps the owner and permissions of the existing files.
awk '/BEGIN CERT/ {n++} n > 1' "$work/cert" >"$work/chain"
n=0
while read -r dir; do
	n=$((n + 1))
	mkdir "$work/old$n"
	cp "$dir"/*.pem "$work/old$n/"
done <"$work/dirs"
restore() {
	n=0
	while read -r dir; do
		n=$((n + 1))
		for file in "$work/old$n"/*.pem; do cat "$file" >"$dir/${file##*/}"; done
	done <"$work/dirs"
	systemctl reload nginx || true
}
trap 'restore; rm -rf "$work"; echo "ERROR: failed, the old certificate was put back" >&2' EXIT
trap 'exit 1' HUP INT TERM

while read -r dir; do
	for file in "$dir"/*.pem; do
		case ${file##*/} in
		cert.pem | fullchain.pem) cat "$work/cert" >"$file" ;;
		chain.pem) cat "$work/chain" >"$file" ;;
		privkey.pem) cat "$work/key" >"$file" ;;
		esac
	done
done <"$work/dirs"
systemctl reload nginx

tries=0
until [ "$(served)" = "$new" ]; do
	tries=$((tries + 1))
	[ $tries -lt 10 ] || { echo "DSM doesn't serve the new certificate" >&2; exit 1; }
	sleep 2
done
trap 'rm -rf "$work"' EXIT
echo "Installed in $(wc -l <"$work/dirs") places, $(openssl x509 -noout -enddate -in "$work/cert")"
[ -z "${soon:-}" ] || fail "$soon"
