# A change to virtax: run a machine before its memory has arrived

virtax 0.1.21 brings all of a machine's memory to the worker before the machine runs. With
[`virtax-early.patch`](virtax-early.patch) the machine runs as soon as the storage server has said which pages are
coming. A page the guest touches before it has arrived is waited for, and fetched ahead of the others.

- **Kernel module** (`worker/kernel`): a layer may be mapped while it is received; faults on pages still coming wait.
- **Storage server** (`worker/storage`): reports the layer as here at once, then fetches the demanded pieces first.
  `VIRTAX_EARLY=1` turns it on.
- [`build.sh`](build.sh) builds both and swaps them into a one-server cluster. [`measure.sh`](measure.sh) times it, run
  by [the workflow](../.github/workflows/virtax-change.yml).

## Measured

One-server virtax cluster on a GitHub runner, its pool on the runner's disk, caches dropped before each wake.
[Run 51868195856](results/run51868195856.txt), 26 December 2026. A machine holds random data in memory; its checksum
is computed again after it is back.

| | Stock | Changed |
|---|---|---|
| 2 GB: wake to first command (median) | 11.87 s (3 wakes) | **1.45 s** (15 wakes, 1.07 to 2.42) |
| 2 GB: from a point to first command | 11.57 s (1) | **1.39 s** (4) |
| 512 MB: wake to first command | 3.47 s (3) | **1.61 s** (15, 1.23 to 4.39) |
| 2 GB: then reading all of the memory | 6.06 s | 11.01 s, as the rest arrives meanwhile |
| 2 GB: hibernate right after a wake | 0.34 s | 35.75 s, it waits for the memory |

Every checksum matched.

## What it is not

An experiment, not for production. Not tested: a pool or worker failing while memory is arriving, moves between
workers, more than one worker, arm64. In one run with 32 pieces in flight (not the default 8), a machine stopped
answering after a wake; why is not known. It does not speed up a fork on the worker that already holds the memory, so
Headstart's forks on one server are no faster with it (its tests pass on it).

## Licence

The patch is a change to [virtax](https://github.com/boxd-sh/virtax), copyright Azin Tech Operating Company B.V., and is
**not** under this repository's Apache-2.0. Its parts in `worker/kernel/` are under GPL-2.0-only; its parts in
`worker/storage/` are under PolyForm Noncommercial 1.0.0 with the Virtax Small Company Exception. Both texts are in
virtax's `LICENSES` folder. Required Notice: Copyright (c) 2026 Azin Tech Operating Company B.V.
