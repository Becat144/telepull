# Synology DSM 7 Native SPK Packaging & Guide Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build dual-architecture (`x86_64` and `arm64`) native Synology DSM 7.0+ `.spk` installer packages for `tg-fnos-dl` v2.0.0 alongside automated verification tests and a complete Synology DSM 7 user guide.

**Architecture:** Keep the existing fnOS `fpk/` packaging untouched, add minimal opt-in Go backend compatibility for Synology FFmpeg paths and DSM 7 SynoACL private directories (`SYNO_ACL_TOLERANT=1`), create a parallel `spk/` DSM 7 package template running under dedicated system internal user `sc-tg-syno-dl`, and build reproducible uncompressed-tar `.spk` archives via pure-Python `scripts/build_spk.py`.

**Tech Stack:** Go 1.22 (`CGO_ENABLED=0`), Vue 3 / Vite, Bash (DSM 7 lifecycle scripts), Python 3.9+ standard library (`tarfile`, `hashlib`, `zlib`, `struct`), `iyear/tdl v0.20.4`.

---

## File Map

- Modify: `.gitattributes` — enforce `eol=lf` on `spk/**` scripts, `INFO`, `.sc`, and licenses.
- Modify: `internal/config/path.go` — add standard Synology DSM 7 FFmpeg binary paths to `DiscoverFFmpeg`.
- Create: `internal/config/owner_unix.go` & `internal/config/owner_windows.go` — cross-platform helper checking whether a `fs.FileInfo` belongs to the current effective UID on Unix.
- Modify: `internal/config/config.go` — support `SYNO_ACL_TOLERANT=1` fallback when `Chmod` returns `EPERM` or SynoACL masks group/other bits on files owned by current UID.
- Modify: `internal/engine/tdl/adapter.go` — tolerate `EPERM` on `Chmod` when `SYNO_ACL_TOLERANT=1` and directory is owned by current UID.
- Modify: `internal/config/config_test.go` — add unit tests for `SYNO_ACL_TOLERANT=1` and Synology FFmpeg discovery.
- Create: `spk/INFO`, `spk/LICENSE`, `spk/conf/privilege`, `spk/conf/resource`, `spk/conf/tg-syno-dl.sc`, `spk/WIZARD_UIFILES/install_uifile`, `spk/app/ui/config` — DSM 7 metadata, wizard, desktop launcher, and firewall port config.
- Create: `spk/scripts/preinst`, `spk/scripts/postinst`, `spk/scripts/preuninst`, `spk/scripts/postuninst`, `spk/scripts/preupgrade`, `spk/scripts/postupgrade`, `spk/scripts/start-stop-status` — DSM 7 lifecycle and multi-share discovery scripts.
- Create: `scripts/build_spk.py`, `scripts/build-spk.ps1`, `scripts/build-spk.sh` — cross-platform `.spk` builder (generates multi-size PNG icons from `fpk/ICON_256.PNG`, compiles Go Linux binaries, bundles `tdl`, verifies permissions/checksums).
- Create: `cmd/server/spk_test.go` — automated verification tests for `spk/` metadata, JSON schemas, Bash script LF/shebangs, wizard credential escaping + `ConsumeInit`, and built `.spk` structure.
- Create: `docs/synology-dsm7-guide.md` & Modify: `README.md` — complete Synology DSM 7 installation, folder authorization, HTTPS reverse proxy, media library integration, and troubleshooting documentation.

---

### Task 1: Go Backend Compatibility for Synology DSM 7 (FFmpeg & SynoACL Tolerance)

**Files:**
- Create: `internal/config/owner_unix.go`
- Create: `internal/config/owner_windows.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/path.go`
- Modify: `internal/engine/tdl/adapter.go`
- Test: `internal/config/config_test.go`

- [ ] **Step 1: Add unit tests for `SYNO_ACL_TOLERANT` and Synology FFmpeg paths in `internal/config/config_test.go`**
- [ ] **Step 2: Run `go test ./internal/config -v` to confirm failure before implementation**
- [ ] **Step 3: Implement UID ownership check (`ownedBySelf`), `SynoACLTolerant()`, `EnsurePrivateDir()`, SynoACL-safe `readPrivate()`, `tdl` log chmod tolerance, and Synology FFmpeg candidate paths**
- [ ] **Step 4: Run `go test ./internal/config ./internal/engine/tdl -v` to verify all tests pass**

---

### Task 2: Create DSM 7 `spk/` Package Metadata, Wizard, UI Config, and Lifecycle Scripts

**Files:**
- Modify: `.gitattributes`
- Create: `spk/INFO`
- Create: `spk/LICENSE`
- Create: `spk/conf/privilege`
- Create: `spk/conf/resource`
- Create: `spk/conf/tg-syno-dl.sc`
- Create: `spk/WIZARD_UIFILES/install_uifile`
- Create: `spk/app/ui/config`
- Create: `spk/scripts/preinst`
- Create: `spk/scripts/postinst`
- Create: `spk/scripts/preuninst`
- Create: `spk/scripts/postuninst`
- Create: `spk/scripts/preupgrade`
- Create: `spk/scripts/postupgrade`
- Create: `spk/scripts/start-stop-status`

- [ ] **Step 1: Update `.gitattributes` so all `spk/` scripts and text configs stay LF**
- [ ] **Step 2: Write `spk/INFO`, `spk/LICENSE`, `spk/conf/*`, `spk/WIZARD_UIFILES/install_uifile`, and `spk/app/ui/config` with LF endings**
- [ ] **Step 3: Write DSM 7 lifecycle scripts (`preinst`, `postinst`, `preuninst`, `postuninst`, `preupgrade`, `postupgrade`, `start-stop-status`) with strict input validation, safe JSON serialization, dynamic writable `/volume*` share discovery, and process group supervision**

---

### Task 3: Create Pure-Python Dual-Architecture `.spk` Builder & Verification Test Suite

**Files:**
- Create: `scripts/build_spk.py`
- Create: `scripts/build-spk.ps1`
- Create: `scripts/build-spk.sh`
- Create: `cmd/server/spk_test.go`

- [ ] **Step 1: Write `cmd/server/spk_test.go` covering `INFO`, JSON schemas, LF Bash scripts, Git Bash execution of `preinst` + `postinst` -> `config.ConsumeInit`, and `.spk` archive inspection**
- [ ] **Step 2: Implement `scripts/build_spk.py` (pure Python stdlib RGBA PNG resizer for `16/24/32/48/64/72/256` icons, Vue build, Go Linux `amd64`/`arm64` static build, `tdl` SHA-256 verification, `package.tgz` + MD5 `checksum`, uncompressed POSIX `.spk` tar with `INFO` first, and archive self-verification) plus `.ps1`/`.sh` wrappers**
- [ ] **Step 3: Run `powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch all` to generate both `dist/tg-syno-dl-2.0.0-x86_64.spk` and `dist/tg-syno-dl-2.0.0-arm64.spk`**
- [ ] **Step 4: Run `go test -v -count=1 ./...` and `go vet ./...` to verify every Go and SPK/FPK package test passes**

---

### Task 4: Write Complete Synology DSM 7 Installation & Usage Documentation

**Files:**
- Create: `docs/synology-dsm7-guide.md`
- Modify: `README.md`

- [ ] **Step 1: Write `docs/synology-dsm7-guide.md` covering architecture selection, Package Center manual installation, wizard fields, shared folder `sc-tg-syno-dl` permissions, DSM Reverse Proxy HTTPS + WebSocket setup, Telegram login & `#标签` routing, Video Station / Emby / Jellyfin / Plex NFO setup, SSH troubleshooting / password reset, and offline `.spk` build commands**
- [ ] **Step 2: Add a clear Synology DSM 7 quick-navigation callout and build section entry in `README.md` without altering existing fnOS instructions**
- [ ] **Step 3: Final verification of generated `.spk` files (size, SHA-256, tar entry order) and full test suite**
