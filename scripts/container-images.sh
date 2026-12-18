#!/usr/bin/env bash
# Builds the container images from the flake (nix/container.nix). Pushes
# them to $IMAGE by digest, without a tag. The release and main-images
# workflows add the tags.
#
# The script makes two variants: latest (with the browser) and slim. Each
# variant is a multi-arch index with an amd64 image and an arm64 image. This
# host builds all four images. An aarch64 builder is not necessary.
#
# The script prints the digest of each index for $GITHUB_OUTPUT, in two
# lines: digest-latest=... and digest-slim=...
#
# HOLACLAW_VERSION sets the version in the binary. If HOLACLAW_VERSION is not
# set, the flake uses the short revision of the commit.
#
# The script logs in to the registry as $GITHUB_ACTOR with $GH_TOKEN.
#
# Usage:
#   IMAGE=ghcr.io/ikitana/holaclaw scripts/container-images.sh >> "$GITHUB_OUTPUT"
set -euo pipefail

: "${IMAGE:?}" "${GITHUB_ACTOR:?}" "${GH_TOKEN:?}"

# The dev shell does not have crane or jq. Get them from the pinned nixpkgs
# of the flake.
for out in $(nix build --inputs-from . nixpkgs#crane nixpkgs#jq --no-link --print-out-paths); do
  if [ -d "$out/bin" ]; then PATH="$out/bin:$PATH"; fi
done

crane auth login ghcr.io -u "$GITHUB_ACTOR" --password-stdin <<< "$GH_TOKEN" >&2

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

for variant in latest slim; do
  case "$variant" in
    latest) output=container ;;
    slim) output=container-slim ;;
  esac
  descriptors=()
  for arch in amd64 arm64; do
    out="$(nix build --impure --no-link --print-out-paths ".#$output-$arch")"
    "$out" > "$tmp/image.tar"
    # Push the image to the digest of its manifest. This push makes no tag.
    # crane prints the reference of the image, with its digest.
    ref="$(crane push "$tmp/image.tar" "$IMAGE@$(crane digest --tarball "$tmp/image.tar")")"
    rm "$tmp/image.tar"
    crane manifest "$ref" > "$tmp/manifest.json"
    crane config "$ref" > "$tmp/config.json"
    descriptors+=("$(jq -c \
      --arg digest "${ref#*@}" \
      --argjson size "$(wc -c < "$tmp/manifest.json")" \
      --slurpfile config "$tmp/config.json" \
      '{mediaType, digest: $digest, size: $size,
        platform: ($config[0] | {architecture, os} + if .variant then {variant} else {} end)}' \
      "$tmp/manifest.json")")
  done
  # crane index append pushes an index only to a tag. Thus the script writes
  # the index here, and calculates its digest before the push. Then crane
  # edit manifest pushes the index to that digest. crane edit manifest reads
  # the new manifest from stdin. It must start from a manifest that exists
  # in the repository: any manifest is satisfactory.
  printf '%s\n' "${descriptors[@]}" |
    jq -cjs '{schemaVersion: 2, mediaType: "application/vnd.oci.image.index.v1+json", manifests: .}' \
    > "$tmp/index.json"
  digest="sha256:$(sha256sum < "$tmp/index.json" | cut -d' ' -f1)"
  crane edit manifest "$ref" -m application/vnd.oci.image.index.v1+json < "$tmp/index.json" > /dev/null
  [ "$(crane digest "$IMAGE@$digest")" = "$digest" ]
  echo "digest-$variant=$digest"
done
