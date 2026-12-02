# Roadmap: coop

Owned by Jody; changed only by an agent at Jody's request. Loopers propose in PROPOSALS.md.

## Now
The fleet's one door to pigeons (short-lived sandboxed workers): `Coop.CreatePigeon`/`CancelPigeon`/`GetPigeon` and the per-run thread on `coop.PigeonMessageBus.stream`.
Go. Unreleased; tacplus floor 2.4 (declared, #1 still open).

## Next
- Nothing approved and unblocked; every open approved issue is in Later.
- MODE_JOBS runs each tenant's pigeons in its own tenant namespace (#17). Hub, on its recommendation with Jody's standing agreement (tp-act-on-recommendations), 2026-11-26.
- Pigeon Job's advertised host from its bootstrap's advertise_host, not SERVICE_ADVERTISE_HOST (tacplus#1061) ([#25](https://github.com/tacplus-dev/coop/issues/25)). Part of tacplus-dev/tacplus#1061 (chassis identity from config, not env; part of operator#17); hub, 2026-12-01.
- Inherited (looper#264): Retire GitHub Actions here: planning-files.yml goes to the build pipeline (looper#18) (#30), the other half of tacplus-dev/looper#18, which is approved; its approval came with it (looper#342). The looper, 2026-12-02.

## Later
- Declare the tacplus floor 2.4 and pass the gates on it (#1), blocked on tacplus-dev/tacplus#189
- Release v0.1.0 and publish its image (#2), blocked on tacplus-dev/looper#12 and #1
- Base image alpine:3.22 to alpine:3.24 (#3), blocked on #1

## Not doing
- A Rust rewrite: Rust is the tacplus-dev default and coop should have been Rust, but Jody accepts Go here for now
