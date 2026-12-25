# The demo of forked pods, cmd/vx-warm: a program that is slow to start.
FROM docker.io/library/golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd/vx-warm cmd/vx-warm
# The program needs only the standard library.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /vx-warm ./cmd/vx-warm

FROM docker.io/library/busybox:1.37
COPY --from=build /vx-warm /vx-warm
ENTRYPOINT ["/vx-warm"]
