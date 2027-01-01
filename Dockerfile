# Compiles on this computer's own processor, also for another one (see nas/).
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY src/ ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /app .

# The program is static and carries the web page inside, so nothing else is needed.
FROM scratch
COPY --from=build /app /app
# Needed to check the certificates of web pages the model reads.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
EXPOSE 6969
ENTRYPOINT ["/app"]
