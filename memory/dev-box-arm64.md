---
name: dev-box-arm64
description: The dev container is aarch64 with no Go installed; use the linux-arm64 Go download, amd64 Go crashes under emulation
metadata:
  type: project
---

The dev container (Ubuntu kernel 6.8, Apple-Silicon VM) is **aarch64** and has no Go on PATH. Install Go from `go1.26.x.linux-arm64.tar.gz`.

**Why:** on 2026-12-18 the linux-amd64 toolchain ran under the host's x86 emulation and crashed randomly ("fatal error: found pointer to free object", compiler/asm segfaults). The arm64 toolchain ran tests and all cross-builds cleanly.

**How to apply:** check `uname -m` before downloading any binary tool. Random Go runtime crashes here mean the binary is the wrong architecture, not that the code is broken.
