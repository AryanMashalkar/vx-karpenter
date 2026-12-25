# One image for the programs: vx-kubelet, which is what it runs unless told, vx-karpenter and vx-console.
FROM docker.io/library/golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /vx-kubelet ./cmd/vx-kubelet
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /vx-karpenter ./cmd/vx-karpenter
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /vx-console ./cmd/vx-console
RUN CGO_ENABLED=0 GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /vx-mesh ./cmd/vx-mesh

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /vx-kubelet /vx-kubelet
COPY --from=build /vx-mesh /vx-mesh
COPY --from=build /vx-karpenter /vx-karpenter
COPY --from=build /vx-console /vx-console
ENTRYPOINT ["/vx-kubelet"]
