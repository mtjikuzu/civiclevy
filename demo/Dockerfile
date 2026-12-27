# syntax=docker/dockerfile:1

# LOCAL EVALUATION ONLY. This image backs the one-command demo in
# demo/compose.yaml. It is not a deployment image: it carries a stand-in virus
# scanner that passes every file, and a demonstration clock seed. Neither
# belongs anywhere real data could arrive.

FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/civiclevy ./cmd/civiclevy \
 && CGO_ENABLED=0 go build -trimpath -o /out/civiclevy-demo ./cmd/civiclevy-demo

FROM alpine:3.24
# The service scans evidence uploads with /usr/bin/clamscan and answers 503
# without it. The demo does not ship ClamAV, so this stand-in reads the file and
# reports it clean. It checks nothing.
RUN printf '%s\n' '#!/bin/sh' \
      'echo "demo stand-in scanner: nothing was scanned" >&2' \
      'cat > /dev/null' \
      'exit 0' > /usr/bin/clamscan \
 && chmod 0755 /usr/bin/clamscan \
 && adduser -S -H -u 10001 demo \
 && mkdir /demo \
 && echo 2026-12-15T12:00:00Z > /demo/clock \
 && chown -R demo /demo
COPY --from=build /out/civiclevy /out/civiclevy-demo /usr/local/bin/
USER demo
EXPOSE 8080
ENTRYPOINT ["civiclevy"]
