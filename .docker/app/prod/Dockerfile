FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
COPY migrations migrations
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /orpheus-telegram ./cmd/orpheus-telegram

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /orpheus-telegram /orpheus-telegram
USER 65532:65532
ENTRYPOINT ["/orpheus-telegram"]
CMD ["serve"]
