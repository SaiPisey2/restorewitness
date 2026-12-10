FROM golang:1.26 AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /restorewitness ./cmd/restorewitness

FROM gcr.io/distroless/static:nonroot
LABEL org.opencontainers.image.source="https://github.com/SaiPisey2/restorewitness"
COPY --from=build /restorewitness /restorewitness
USER 65532:65532
ENTRYPOINT ["/restorewitness"]
