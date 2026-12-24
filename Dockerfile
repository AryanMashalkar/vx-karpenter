# The vx-kubelet image.
FROM docker.io/library/golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /vx-kubelet ./cmd/vx-kubelet

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /vx-kubelet /vx-kubelet
ENTRYPOINT ["/vx-kubelet"]
