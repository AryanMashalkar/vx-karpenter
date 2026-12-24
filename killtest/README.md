# Make-or-break test

Runs in CI on one GitHub-hosted runner (`.github/workflows/killtest.yml`); passed 24 December 2026, see `results-2026-12-24.txt`.
On your own server: install virtax (https://docs.virtax.dev/setup/install/one-server), then `bash killtest.sh`; `bash killtest.sh clean` removes the machines.
The virtax worker holds back machines' disk writes while its disk has under 20 GiB free.
