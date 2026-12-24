#!/usr/bin/env bash
# Regenerates internal/pb from proto/ (virtax's API definitions, Apache-2.0).
# Needs: pip install grpcio-tools; go install protoc-gen-go and protoc-gen-go-grpc.
set -euo pipefail
cd "$(dirname "$0")/.."
mod=github.com/AryanMashalkar/vx-karpenter
opts=()
for f in $(cd proto && find . -name '*.proto' | sed 's|^\./||'); do
  case $f in
    virtax/control/*) p=control/$(basename "$f" .proto) ;;
    *) p=$(dirname "${f#virtax/}") ;;
  esac
  name=${p//\//}
  opts+=(--go_opt="M$f=$mod/internal/pb/$p;${name}pb" --go-grpc_opt="M$f=$mod/internal/pb/$p;${name}pb")
done
rm -rf internal/pb
python3 -m grpc_tools.protoc -I proto --plugin="protoc-gen-go=$(go env GOPATH)/bin/protoc-gen-go" \
  --plugin="protoc-gen-go-grpc=$(go env GOPATH)/bin/protoc-gen-go-grpc" \
  --go_out=. --go_opt=module=$mod --go-grpc_out=. --go-grpc_opt=module=$mod "${opts[@]}" \
  $(cd proto && find . -name '*.proto' | sed 's|^\./||')
