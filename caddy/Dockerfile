# Caddy with the plugin that proves to Let's Encrypt, through DuckDNS, that the
# domain is ours. The standard image has no DNS plugins.
FROM --platform=$BUILDPLATFORM caddy:2.11.9-builder-alpine AS build
ARG TARGETOS TARGETARCH
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH xcaddy build v2.11.9 --with github.com/caddy-dns/duckdns@v0.5.0

FROM caddy:2.11.9-alpine
COPY --from=build /usr/bin/caddy /usr/bin/caddy
COPY Caddyfile /etc/caddy/Caddyfile
