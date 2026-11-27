FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
ARG VERSION=dev TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /freebox-tv .

# static + CA certificates (the fallback playlist is HTTPS), runs as nonroot
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /freebox-tv /freebox-tv
EXPOSE 8765
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=10s CMD ["/freebox-tv", "healthcheck"]
ENTRYPOINT ["/freebox-tv"]
