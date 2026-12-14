# History: coop

Append-only: add entries at the end, never edit or remove one (CI enforces it). One line each:
`- <YYYY-MM-DD> <who: looper|agent|jody> <kind: issue|decision|release|deploy> <one line> (<links>)`

- 2026-10-28 looper issue golang.org/x/net v0.57.0 has 5 reachable HTTP/2 vulnerabilities (GO-2026-6603/6610/6611/6612/6617): bump to v0.62.0 (#4, ae1732e)
- 2026-11-06 looper issue Declare the tacplus floor: 2.4 (#1)
- 2026-11-06 looper issue tacplus floor 2.5 is behind the latest released line (2.6): move the floor to 2.6 and commit tacplus.lock (#8, e4fe5d1)
- 2026-11-06 looper issue Base image: bump alpine:3.22 to the latest line, alpine:3.24 (#3)
- 2026-11-06 looper issue Write records to Stratum through its write surface: Stratum no longer ingests them from the event bus (#5, de2177d)
- 2026-11-07 looper issue Gates fail on main: stratum needs tacplus 2.5; move the floor from 2.4 to 2.5 (#6)
- 2026-11-15 looper release v0.1.1 (https://github.com/tacplus-dev/coop/releases/tag/v0.1.1)
- 2026-11-15 looper issue gosec G703 (HIGH, CWE-22) at cmd/coop/main.go:130: os.ReadFile(os.Getenv("BOOTSTRAP_CONFIG")) fails the build's security checks (#12)
- 2026-11-15 looper release v0.1.2 (https://github.com/tacplus-dev/coop/releases/tag/v0.1.2)
- 2026-11-15 looper issue STATE.md Blocked on names closed tacplus-dev/tacplus#313: name tacplus-dev/tacplus#327 (traced helpers, 2.7) instead (#10, f111dc3)
- 2026-11-15 looper issue STATE.md Blocked on still names the closed tacplus-dev/tacplus#313 (as history): the Blocked-on check reads it as a blocker; name only tacplus-dev/tacplus#327 and #7 (#13, fdea07d)
- 2026-11-15 looper release v0.1.3 (https://github.com/tacplus-dev/coop/releases/tag/v0.1.3)
- 2026-11-15 looper issue GO-2026-6859 (net/http, stdlib) reachable: the pinned build:2.6.1 compiles with go1.27.3; move tacplus.lock to 2.6.8 (go1.27.4) (#9, b4bbe34)
- 2026-11-16 looper issue Release: tag vMAJOR.MINOR.PATCH (start at v0.1.0) and publish its image (#2)
- 2026-11-16 looper issue semgrep github-actions-mutable-action-tag (MEDIUM, 6 new): release.yml:54,94,99,110,111,112 use actions by tag, not SHA (#2) (#11)
- 2026-11-17 looper issue Security checks: new non-blocking trivy DS-0026 (LOW), the Dockerfile has no HEALTHCHECK: fix or except (#15)
- 2026-11-17 looper issue Release image runs launcher c54ae30, before launcher#7's fix of its TLS health probe skipping certificate verification (gosec G402, HIGH) (#14)
- 2026-11-18 looper issue trivy DS-0001 (MEDIUM, new) at Dockerfile:24: FROM launcher-${TARGETARCH} names a stage through an ARG, which trivy reads as an untagged image (#16)
- 2026-11-23 looper release v0.1.6 (https://github.com/tacplus-dev/coop/releases/tag/v0.1.6)
- 2026-11-23 looper issue STATE.md: Blocked on names closed tacplus-dev/tacplus#327; coop now waits on the 2.7.0 release (tacplus-dev/tacplus#954) (#19)
- 2026-11-23 looper issue Pinned images behind their lines: relock (tacplus.lock: tacplus 2.6.13 → 2.6.14, and 1 more) (#18)
- 2026-11-25 looper issue Pinned images behind their lines: relock (Dockerfile: alpine:3.24 → alpine:3.24) (#21)
- 2026-11-26 looper issue MODE_JOBS: run each tenant's pigeons in its own tenant namespace (tac-<deployment>-<tid>), not one pigeons_namespace (#17)
- 2026-11-28 looper issue Pinned images behind their lines: relock (tacplus.lock: tacplus 2.6.14 → 2.6.16, and 1 more) (#22)
- 2026-11-29 looper issue Pinned images behind their lines: relock (tacplus.lock: tacplus 2.6.16 → 2.6.17, and 1 more) (#23)
- 2026-12-01 looper release v0.1.7 (https://github.com/tacplus-dev/coop/releases/tag/v0.1.7)
- 2026-12-01 looper release v0.2.0 (https://github.com/tacplus-dev/coop/releases/tag/v0.2.0)
- 2026-12-01 looper release v0.2.1 (https://github.com/tacplus-dev/coop/releases/tag/v0.2.1)
- 2026-12-01 looper release v0.2.2 (https://github.com/tacplus-dev/coop/releases/tag/v0.2.2)
- 2026-12-02 looper issue Release image base pinned by digest, not the floating tag (#20)
- 2026-12-01 looper issue Trace propagation: CreatePigeon, CancelPigeon, GetPigeon, OnMessage and CoopConfig drop the inbound trace_id on every downstream call, and no test asserts it (#7)
- 2026-12-02 looper release v0.2.3 (https://github.com/tacplus-dev/coop/releases/tag/v0.2.3)
- 2026-12-07 agent issue The release image ships alpine 3.24.4's OpenSSL 3.5.9-r0 and busybox 1.37.0-r31 (7 fixable HIGHs): apk upgrade with floors libssl3, libcrypto3 3.5.10-r0, busybox 1.37.0-r32 (#31)
- 2026-12-08 looper release pipeline would refuse the image at publish (main 210d43e: bin/coop): gates build bin/coop-linux-{amd64,arm64}, the Dockerfile COPYs its platform's
- 2026-12-08 looper issue tacplus pinned to main at 5e7e5901 (its main release) instead of the tag 2.8.0, with the main-built build image 20261207-5728ae2: the release cycle pins a tacplus main build (rule 5), and the fleet refuses a release built with another tacplus than main's (fleet-seatrials ci/releases.sh, D4) (tacplus-dev/tacplus#1169)
- 2026-12-08 project looper A pigeon Job advertises pigeon-<run>.pigeons.<ns>.svc.cluster.local: its pod gets hostname pigeon-<run> and subdomain pigeons (the headless Service the operator renders in each pigeons namespace, option B), its bootstrap.yaml gets advertise_host set per Job, and SERVICE_ADVERTISE_HOST is gone: a chassis generated by tacplus since tacplus#1061 reads no such variable and advertised its pod name, which kernel refuses (#25)
- 2026-12-08 project looper A MODE_JOBS run moves to RUNNING when its own pigeon first speaks (a FROM_PIGEON message whose sender is the run's recorded pigeon SPIFFE id, parsed as FromPigeon), so Tick's ready_timeout_ms no longer fails a working pigeon; a message from any other identity, for an unknown run or a run in another state changes nothing; mock runs unchanged (#32)
- 2026-12-08 project looper The restart reconcile (MODE_JOBS: the runner against the live runs, lost runs ended FAILED) stays due until one delivery completes it: a failure reading the runs, reconciling or ending a run is that delivery's error and the next MODE_JOBS config retries, serialized under its own mutex; a non-JOBS config never consumes it (#34; coop#33 is #32, fixed by cbf39e2)
- 2026-12-08 project looper tacplus.lock: tacplus main commit 5e7e5901 → 591a2681 (the chassis: Go pool drops its active endpoint when none is routable, Rust static pool keeps redialing endpoints down at startup, Rust/Java keep the refresh token across renewals: tacplus#1246, #1248, #1249); build image unchanged

- 2026-12-09: pigeon Jobs carry the tenant's scheduling policy from coop's config: a typed `pigeon_scheduling` (tolerations, node_selector, required node_affinity terms) on Config, copied exactly onto the Job's pod; absent = the pod as before; the operator renders it from its tenant scheduling helper (operator#89) (#35).
- 2026-12-10 project looper: pin tacplus main 4437592c (tacplus#1256: the explicit tenant settings-write grant; stratum's contract now declares its SliceWriter, which an older tacplus cannot read); build image unchanged.
- 2026-12-10 project looper: golang.org/x/net v0.62.0 → v0.64.0 (GO-2026-7051, GO-2026-7052, tacplus#1169); tidy moved golang.org/x/text v0.44.0, golang.org/x/sys v0.50.0, golang.org/x/term v0.48.0 with it; the go1.27.5 standard library (GO-2026-7037/7038/7039/7049/7051/7052) comes with the tacplus build image published after its go1.27.5 floor, pinned in a following commit
- 2026-12-10 project looper: go.mod selects toolchain go1.27.5 (GO-2026-7037/7038/7039/7049/7051/7052, tacplus#1169): the build image (build:20261207-5728ae2, go1.27.4) runs with GOTOOLCHAIN=auto, so its go switches to go1.27.5 for this module, and the binary and `govulncheck ./...` show go1.27.5; a GOTOOLCHAIN=local build ignores the line rather than failing. Redundant, and harmless, once the build image pin carries go1.27.5
- 2026-12-11 project looper: tacplus pin → main d235a070 (#1261 no network write on fleet config roots, #1260 flock purge) and build image 20261211-b087e16 (go1.27.5, x/net 0.64.0; tacplus#1169)
- 2026-12-11 project looper: launcher v0.1.0 → v0.1.1 (launcher 50b47a5: go1.27.5, x/net 0.64.0; v0.1.0 carried go1.27.4's GO-2026-7037/7038/7039/7049/7051/7052; tacplus#1169)
- 2026-12-11 project looper: tacplus pin → main 6c553eec, tacplus's release commit (same compiler as d235a070; D4 matches records by exact commit; tacplus#1169)
- 2026-12-11 project looper: tacplus pin → main 7fcf10b4, the rustls 0.23.49 builder fix (D4 matches records by exact commit; tacplus#1169)
- 2026-12-12 project looper: tacplus pin → main b02000fe, the post-acceptance batch (kernel#35 tid, #1259, #132 trace publisher import, #1038; tacplus#1169)
- 2026-12-13 project looper: tacplus pin → main 987bf3cd (#1038: the fleet build table from registry declarations; the fleet release check wants records built with tacplus's release record)
- 2026-12-14 project looper: tacplus pin → main 8a65bbc1 (#1169: the Go pool keeps its active endpoint through a health blip; the fleet release check wants records built with tacplus's release record)
