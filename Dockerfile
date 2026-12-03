FROM --platform=$BUILDPLATFORM golang:1.22 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY src/ ./src/
RUN go vet ./... && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(dpkg --print-architecture)} \
    go build -trimpath -ldflags="-s -w" -o /netmon ./src

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /netmon /netmon
USER 65532:65532
ENTRYPOINT ["/netmon"]
