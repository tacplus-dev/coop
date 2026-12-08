#!/usr/bin/env bash
# Copyright (c) 2026 Jody Scott
# SPDX-License-Identifier: Apache-2.0
#
# Tests of the release scripts (.github/workflows/release.yml): the image tags a release gets
# (ci/release-tags.sh), whether its GitHub release is Latest (ci/release-latest.sh), its notes
# (ci/release-notes.sh) and the images ci/release-image.sh builds and pushes, against a fake docker.
# Each runs in a scratch repository with the tags it names. Run by `just gates`.
set -euo pipefail

ci="$(cd "$(dirname "$0")" && pwd)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
failed=0

check() { # name got want
  if [[ "$2" == "$3" ]]; then echo "ok   $1"; else echo "FAIL $1: got [$2], want [$3]"; failed=1; fi
}

# A repository with one commit per tag, in the order given; each commit's subject is "c-<tag>".
repo() {
  local dir="$scratch/$1"; shift
  rm -rf "$dir"; mkdir -p "$dir"; cd "$dir"
  git init -q -b main
  git config user.email t@example.com; git config user.name t; git config commit.gpgsign false; git config tag.gpgsign false
  git commit -q --allow-empty -m root
  for t in "$@"; do git commit -q --allow-empty -m "c-$t"; git tag -a -m "$t" "$t"; done
}

# The line tag: only to the line's highest release, never backwards, never another line.
repo tags v0.1.0
check "first release gets its line" "$("$ci/release-tags.sh" v0.1.0)" "0.1.0 0.1"
git commit -q --allow-empty -m next; git tag v0.1.1
check "v0.1.1 moves 0.1" "$("$ci/release-tags.sh" v0.1.1)" "0.1.1 0.1"
check "v0.1.0 again does not move 0.1 back" "$("$ci/release-tags.sh" v0.1.0)" "0.1.0"
repo lines v0.1.0 v0.1.9 v0.2.0 v0.1.10
check "patch 10 is above 9" "$("$ci/release-tags.sh" v0.1.10)" "0.1.10 0.1"
check "a lower patch does not move its line back" "$("$ci/release-tags.sh" v0.1.9)" "0.1.9"
check "the newer line keeps its tag" "$("$ci/release-tags.sh" v0.2.0)" "0.2.0 0.2"
check "a pre-release gets its own tag only" "$("$ci/release-tags.sh" v0.3.0-rc.1)" "0.3.0-rc.1"
check "not a version" "$("$ci/release-tags.sh" 0.1 2>/dev/null || echo refused)" "refused"
check "a tag that is not vX.Y.Z" "$("$ci/release-tags.sh" release-1 2>/dev/null || echo refused)" "refused"

# Latest: the highest release only, never a patch on an older line nor a pre-release.
check "the highest release is Latest" "$("$ci/release-latest.sh" v0.2.0)" "--latest"
check "a patch on an older line is not Latest" "$("$ci/release-latest.sh" v0.1.10)" "--latest=false"
check "a pre-release" "$("$ci/release-latest.sh" v0.3.0-rc.1)" "--prerelease"
repo latest v0.9.0 v0.10.0
check "0.10 is above 0.9" "$("$ci/release-latest.sh" v0.10.0)" "--latest"
check "0.9 is below 0.10" "$("$ci/release-latest.sh" v0.9.0)" "--latest=false"

# Notes: the commits since the previous release by version, every commit for the first.
repo notes v0.1.0
git checkout -q -b release/0.1; git commit -q --allow-empty -m c-v0.1.1; git tag v0.1.1
git checkout -q main; git commit -q --allow-empty -m c-v0.2.0; git tag v0.2.0
notes() { "$ci/release-notes.sh" "$1" | sed -E 's/ \([0-9a-f]+\)$//' | tr '\n' '|'; }
check "the first release lists every commit" "$(notes v0.1.0)" "Changes:||- c-v0.1.0|- root|"
check "a patch on an older line lists that line's commits" "$(notes v0.1.1)" "Changes since v0.1.0:||- c-v0.1.1|"
check "a release follows the previous release by version" "$(notes v0.2.0)" "Changes since v0.1.1:||- c-v0.2.0|"
check "not a version" "$("$ci/release-notes.sh" 0.2 2>/dev/null || echo refused)" "refused"

# The image: one image per platform from the Dockerfile and the binaries beside it, then one index under
# every tag. A fake docker records what it is asked.
mkdir -p "$scratch/bin" "$scratch/src" "$scratch/out/amd64" "$scratch/out/arm64" "$scratch/launcher"
cat > "$scratch/bin/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker $*" >> "$DOCKER_LOG"
if [[ "$1 $2" == "buildx build" ]]; then
  while (($#)); do
    [[ "$1" == --metadata-file ]] && printf '{"containerimage.digest":"sha256:%s"}' "$ARCH_SEEN" > "$2"
    [[ "$1" == --platform ]] && ARCH_SEEN="${2#linux/}"
    shift
  done
fi
EOF
chmod +x "$scratch/bin/docker"
echo "FROM scratch" > "$scratch/src/Dockerfile"
for a in amd64 arm64; do echo "coop-$a" > "$scratch/out/$a/coop"; echo "launcher-$a" > "$scratch/launcher/launcher-linux-$a"; done
image() { # PLATFORMS args...
  local platforms="$1"; shift
  : > "$scratch/docker.log"
  PATH="$scratch/bin:$PATH" DOCKER_LOG="$scratch/docker.log" IMAGE=ghcr.io/t/coop PLATFORMS="$platforms" \
    CONTEXT_DIR="$scratch/ctx" "$ci/release-image.sh" "$scratch/src" "$scratch/out" "$scratch/launcher" "$@" > /dev/null
}
image arm64 0.1.1 abc123 0.1.1 0.1
check "arm64 only by default: one build" "$(grep -c 'buildx build' "$scratch/docker.log")" "1"
check "it is built for linux/arm64, labelled" \
  "$(grep -o -- '--platform linux/arm64 --build-arg VERSION=0.1.1 --build-arg VCS_REF=abc123' "$scratch/docker.log")" \
  "--platform linux/arm64 --build-arg VERSION=0.1.1 --build-arg VCS_REF=abc123"
check "its context holds the arm64 binaries" "$(cat "$scratch/ctx/arm64/bin/coop-linux-arm64" "$scratch/ctx/arm64/launcher-linux-arm64")" "coop-arm64
launcher-arm64"
check "its context has no bin/coop for a Dockerfile that does not COPY it" "$(ls "$scratch/ctx/arm64/bin")" "coop-linux-arm64"
check "the index is tagged with each tag" "$(grep 'imagetools create' "$scratch/docker.log")" \
  "docker buildx imagetools create -t ghcr.io/t/coop:0.1.1 -t ghcr.io/t/coop:0.1 ghcr.io/t/coop@sha256:arm64"
image "arm64 amd64" 0.1.1 abc123 0.1.1
check "both platforms: two builds" "$(grep -c 'buildx build' "$scratch/docker.log")" "2"
check "both platforms: one index over both" "$(grep 'imagetools create' "$scratch/docker.log")" \
  "docker buildx imagetools create -t ghcr.io/t/coop:0.1.1 ghcr.io/t/coop@sha256:arm64 ghcr.io/t/coop@sha256:amd64"
image arm64 0.1.1 abc123
check "no tags: the dry run pushes nothing" "$(grep -c 'push=true\|imagetools' "$scratch/docker.log" || true)" "0"
check "an unknown platform is refused" "$(image "arm64 s390x" 0.1.1 abc123 2>/dev/null && echo built || echo refused)" "refused"
# A tag whose Dockerfile still COPYs bin/coop (v0.2.4 and before) gets it too.
printf 'FROM scratch\nCOPY bin/coop /usr/local/bin/coop\n' > "$scratch/src/Dockerfile"
image arm64 0.1.1 abc123
check "an older Dockerfile's context holds bin/coop too" "$(cat "$scratch/ctx/arm64/bin/coop" "$scratch/ctx/arm64/bin/coop-linux-arm64")" "coop-arm64
coop-arm64"

# The launcher the Dockerfile ships: a release at or after v0.1.0, the first whose health probe verifies the
# child's certificate (tacplus-dev/launcher#7, #14), each platform's binary pinned by its sha256; and a probe
# it passes, the chassis's plaintext health_probe_port, since 8443 (TLS) with no HEALTH_CA fails every probe.
dockerfile="$ci/../Dockerfile"
launcher="$(sed -n -E 's/^ARG LAUNCHER_VERSION=(v[0-9]+\.[0-9]+\.[0-9]+)$/\1/p' "$dockerfile")"
check "the launcher is a release at or after v0.1.0" \
  "$([[ -n "$launcher" ]] && printf '%s\n' v0.1.0 "$launcher" | sort -V -C && echo yes || echo "no: [$launcher]")" "yes"
for a in amd64 arm64; do
  check "the launcher's $a binary is pinned by sha256" \
    "$(grep -c -E "^ADD --checksum=sha256:[0-9a-f]{64} .*/releases/download/\\\$\{LAUNCHER_VERSION\}/launcher-linux-$a /launcher-linux-$a$" "$dockerfile")" "1"
done
check "the image's launcher is its own platform's binary" \
  "$(grep -c -x 'COPY --from=launcher /launcher-linux-${TARGETARCH} /usr/local/bin/launcher' "$dockerfile")" "1"
check "TARGETARCH is declared in the stage that copies it" \
  "$(sed -n '/^FROM \${BASE_IMAGE}$/,$p' "$dockerfile" | grep -c -x 'ARG TARGETARCH')" "1"
# trivy reads a FROM whose name is built from an ARG as an untagged image (DS-0001, #16): only
# ${BASE_IMAGE}, whose default is tagged and pinned by digest, may be one.
check "no FROM names an image or stage through a variable but \${BASE_IMAGE}" \
  "$(grep -E '^FROM ' "$dockerfile" | grep -F '$' | grep -v -c -x 'FROM ${BASE_IMAGE}' || true)" "0"
check "the base image's default is tagged and pinned by digest" \
  "$(grep -c -E '^ARG BASE_IMAGE=[^:@ ]+:[^:@ ]+@sha256:[0-9a-f]{64}$' "$dockerfile")" "1"
# Every image the release builds from is pinned by digest, never a floating tag (roadmap
# decisions/security-gates-ship-only-2026-11-23.md, point 2; #20): each FROM, ${BASE_IMAGE} read as its
# default, is <image>:<tag>@sha256:<digest> or a stage built above. scratch is no image: nothing to pull.
unpinned() { # Dockerfile -> each FROM's image not pinned by digest, one a line
  awk -v base="$(sed -n -E 's/^ARG BASE_IMAGE=(.+)$/\1/p' "$1")" 'toupper($1) == "FROM" {
       i = 2; while ($i ~ /^--/) i++; img = $i; if (img == "${BASE_IMAGE}") img = base
       if (img != "scratch" && !(img in stage) && img !~ /^[^:@ ]+:[^:@ ]+@sha256:[0-9a-f]{64}$/) print img
       if (toupper($(i + 1)) == "AS") stage[$(i + 2)] = 1
     }' "$1"
}
check "every FROM is pinned by digest" "$(unpinned "$dockerfile")" ""
# Exactly scratch passes unpinned (the launcher stage's FROM scratch); a stage passes only once built above.
printf '%s\n' 'FROM scratch AS launcher' 'FROM scratchy' 'FROM scratch:latest' 'FROM alpine:3.24' 'FROM later' \
  'FROM launcher' 'FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS later' \
  > "$scratch/pinned.Dockerfile"
check "the pin check passes exactly scratch and a stage built above" "$(unpinned "$scratch/pinned.Dockerfile" | tr '\n' ' ')" \
  "scratchy scratch:latest alpine:3.24 later "
check "the launcher is no longer taken from beside the Dockerfile" "$(grep -c 'COPY launcher-linux' "$dockerfile" || true)" "0"
check "the probe is the plaintext health port" "$(grep -o -E 'HEALTH_PORT=[0-9]+' "$dockerfile")" "HEALTH_PORT=8444"
check "the plaintext probe has no CA" "$(grep -c 'HEALTH_CA=' "$dockerfile" || true)" "0"

# The image takes the Alpine fixes its base tag lags (#31): its stage runs apk upgrade, then fails the build
# below the fixed OpenSSL (CVE-2026-107494, CVE-2026-124709) and busybox (busybox, ssl_client: CVE-2026-140044).
# The RUN script that does it is the last stage's, its lines joined as docker joins them, and it parses (bash -n:
# bash reads every construct the script's sh uses).
stage="$(awk 'toupper($1) == "FROM" { s = "" } { s = s $0 "\n" } END { printf "%s", s }' "$dockerfile")"
upgrade="$(awk '/^RUN apk upgrade --no-cache / { on = 1 } on { l = $0; more = sub(/\\$/, "", l); printf "%s", l; if (!more) exit }' <<<"$stage" | sed '1s/^RUN //')"
for want in 'apk add --no-cache' 'libssl3=3.5.10-r0' 'libcrypto3=3.5.10-r0' 'busybox=1.37.0-r32' 'ssl_client=1.37.0-r32' 'apk version -t' 'exit 1'; do
  check "the last stage's apk upgrade holds '$want'" "$(grep -qF -e "$want" <<<"$upgrade" && echo yes || echo no)" "yes"
done
check "the apk upgrade's RUN script parses" "$(bash -n <<<"$upgrade" 2>&1 && echo ok)" "ok"

# The release pipeline (tacplus-dev/looper's publish) builds the image for linux/amd64 and linux/arm64 in one
# build, from what the gates built on one machine: the Dockerfile COPYs the binary of its platform, by a
# ${TARGETARCH} path, and nothing from beside it without one, or one machine's binary would ship in every
# platform's image.
instructions="$(awk '/^[[:space:]]*#/ { next } { l = l $0 } /\\[[:space:]]*$/ { sub(/\\[[:space:]]*$/, " ", l); next } { print l; l = "" }' "$dockerfile")"
check "the last stage COPYs its platform's coop" \
  "$(grep -cxF 'COPY bin/coop-linux-${TARGETARCH} /usr/local/bin/coop' <<<"$stage")" "1"
check "the last stage declares ARG TARGETARCH before that COPY" \
  "$(awk '/^ARG TARGETARCH$/ { a = 1 } /^COPY bin\/coop-linux-/ { print (a ? "yes" : "no"); exit }' <<<"$stage")" "yes"
beside="$(while read -r ins args; do
  [[ "${ins^^}" == COPY || "${ins^^}" == ADD ]] && [[ " $args" != *" --from="* ]] || continue
  read -ra w <<<"$(sed -E 's/(^|[[:space:]])--[a-z-]+(=[^[:space:]]*)?/ /g' <<<"$args")"
  for a in "${w[@]:0:${#w[@]}-1}"; do [[ "$a" == *://* || "$a" == *'${TARGETARCH}'* ]] || printf '%s ' "$a"; done
done <<<"$instructions")"
check "nothing is copied from beside the Dockerfile without \${TARGETARCH}" "$beside" ""
# The gates build that binary for both platforms (`binaries`, with a go that only says what it was asked).
root="$(cd "$ci/.." && pwd)"
mkdir -p "$scratch/go" "$scratch/binaries"
printf '#!/usr/bin/env bash\necho "CGO_ENABLED=$CGO_ENABLED GOOS=$GOOS GOARCH=$GOARCH go $*" >>"$GO_LOG"\n' >"$scratch/go/go"
chmod +x "$scratch/go/go"
GO_LOG="$scratch/go.log" PATH="$scratch/go:$PATH" \
  just --justfile "$root/justfile" --working-directory "$scratch/binaries" --no-deps binaries >/dev/null 2>&1 || true
check "just binaries builds coop for amd64 and arm64" "$(cat "$scratch/go.log" 2>/dev/null)" \
  "$(for arch in amd64 arm64; do echo "CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags=-s -w -o bin/coop-linux-$arch ./cmd/coop"; done)"
check "the gates run just binaries" "$(just --justfile "$root/justfile" --show gates | grep -cw binaries)" "1"

exit "$failed"
