FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /app .

# The program is static and carries the web page inside, so nothing else is needed.
FROM scratch
COPY --from=build /app /app
# Needed to check the certificates of web pages the model reads.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
EXPOSE 6969
ENTRYPOINT ["/app"]
