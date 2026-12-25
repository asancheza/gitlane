FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /gitlane ./cmd/gitlane

FROM alpine:3.23
RUN apk add --no-cache ca-certificates git kubectl \
    && addgroup -g 1000 gitlane \
    && adduser -D -u 1000 -G gitlane gitlane \
    && mkdir /data && chown 1000:1000 /data
COPY --from=build /gitlane /usr/local/bin/gitlane
USER 1000:1000
EXPOSE 8080
ENTRYPOINT ["gitlane"]
CMD ["--listen", "0.0.0.0:8080", "--config", "/config/projects.json", "--data", "/data", "--token-file", "/credentials/token"]
