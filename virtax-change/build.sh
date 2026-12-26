#!/usr/bin/env bash
# Builds virtax 0.1.21 with virtax-change/virtax-early.patch and swaps the host module and the storage server on this server.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
commit=defc4b89c7bf02fb8206424f1e828d8444fabe9f
src=$HOME/virtax-src
git clone -q --depth 1 --branch v0.1.21 https://github.com/boxd-sh/virtax.git "$src"
cd "$src"
[ "$(git rev-parse HEAD)" = "$commit" ]
git apply "$here/virtax-early.patch"

curl -fsSLo /tmp/zig.tar.xz https://ziglang.org/download/0.17.1/zig-x86_64-linux-0.17.1.tar.xz
echo "3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a  /tmp/zig.tar.xz" | sha256sum -c || sha256sum /tmp/zig.tar.xz
mkdir -p /tmp/zig && tar -xJf /tmp/zig.tar.xz -C /tmp/zig --strip-components=1
export PATH=/tmp/zig:$HOME/.cargo/bin:$PATH

# The host module, built by DKMS as the release's package is, from the patched sources.
cd worker/kernel
mapfile -t words < <(grep -v '^#' zig-as-c | tr -s ' \t' '\n' | sed '/^$/d')
zig "${words[@]}" -femit-bin=/tmp/host.c zig/host.zig
installed=$(echo /usr/src/virtax-host-*)
sudo cp /tmp/host.c "$installed/host.c"
sudo cp c/*.[ch] "$installed/c/"
version=${installed##*virtax-host-}
sudo dkms remove -m virtax-host -v "$version" --all
sudo dkms install -m virtax-host -v "$version"

# The storage server.
cd "$src"
command -v rustup >/dev/null || curl -fsSL https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain none
VIRTAX_RELEASE=0.1.21 VIRTAX_COMMIT=$commit cargo build --release --locked --package virtax-storage --bin virtax-storage-early
systemctl cat virtax-storage
argv=$(systemctl show -p ExecStart --value virtax-storage | sed -n 's/.*argv\[\]=\([^;]*\) ;.*/\1/p')
args=${argv#* }
echo "storage server ran as: $argv"
[ -n "$args" ]
sudo install -m 755 target/release/virtax-storage-early /usr/local/bin/virtax-storage-early

sudo systemctl stop virtax-worker virtax-storage
sudo rmmod virtax_host
sudo modprobe virtax_host
sudo mkdir -p /etc/systemd/system/virtax-storage.service.d
printf '[Service]\nEnvironment=VIRTAX_EARLY=%s\nExecStart=\nExecStart=/usr/local/bin/virtax-storage-early %s\n' "${EARLY:-1}" "$args" | sudo tee /etc/systemd/system/virtax-storage.service.d/early.conf >/dev/null
sudo systemctl daemon-reload
sudo systemctl start virtax-storage virtax-worker
sleep 10
systemctl is-active virtax-storage virtax-worker
