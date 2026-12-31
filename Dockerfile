FROM node:lts-alpine AS assets
WORKDIR /src
COPY package*.json ./
RUN npm ci --ignore-scripts
COPY input.css build-terminal.mjs ./
COPY cmd/incus-wrapper/*.html cmd/incus-wrapper/
RUN npm run build

FROM golang:alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/httpapi/*.go internal/httpapi/
COPY internal/audit/*.go internal/audit/
COPY internal/guard/*.go internal/guard/
COPY internal/terminal/*.go internal/terminal/
COPY internal/auth/*.go internal/auth/
COPY internal/config/*.go internal/config/
COPY internal/incuspool/*.go internal/incuspool/
COPY cmd/incus-wrapper/*.go cmd/incus-wrapper/*.js cmd/incus-wrapper/*.html cmd/incus-wrapper/
COPY --from=assets /src/cmd/incus-wrapper/app.css cmd/incus-wrapper/
COPY --from=assets /src/cmd/incus-wrapper/vendor/ cmd/incus-wrapper/vendor/
ARG VERSION=dev
RUN go version && CGO_ENABLED=0 go build -trimpath -ldflags="-X main.version=${VERSION}" -o /incus-wrapper ./cmd/incus-wrapper

FROM alpine:latest
COPY --from=build /incus-wrapper /usr/local/bin/incus-wrapper
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/incus-wrapper"]
