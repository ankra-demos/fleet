FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/fleet-simulator ./cmd/fleet-simulator

FROM alpine:3.24
RUN apk --no-cache upgrade && apk add --no-cache tini && addgroup -S -g 65532 app && adduser -S -u 65532 -G app app
COPY --from=build /out/fleet-simulator /usr/local/bin/fleet-simulator
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/sbin/tini", "--"]
CMD ["/usr/local/bin/fleet-simulator"]
