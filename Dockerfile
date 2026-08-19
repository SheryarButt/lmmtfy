FROM golang:1.21-alpine AS builder

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o lmmtfy main.go

FROM alpine:latest

# Runtime tools. helm drives chart operations, skopeo copies images preserving
# multi-architecture manifests, and the docker client is the fallback copier.
# These come from Alpine packages rather than helm's install script, which is
# written for bash and does not run on this image.
RUN apk add --no-cache \
      ca-certificates \
      helm \
      skopeo \
      docker-cli

WORKDIR /work

COPY --from=builder /app/lmmtfy /usr/local/bin/lmmtfy

ENTRYPOINT ["lmmtfy"]
