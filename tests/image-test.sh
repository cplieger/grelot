#!/bin/sh
# A server whose data folder nobody has mounted ends at once and says why, or all data would be gone at its next update.
set -eu

image=${1:-ci-smoke:latest}
name=smoke-grelot-mount-$$
trap 'docker rm -f -v "$name" >/dev/null 2>&1 || true' EXIT

docker run -d --name "$name" --read-only -e GRELOT_TOKEN=smoke-token-not-a-secret "$image" >/dev/null
if ! code=$(timeout 60 docker wait "$name"); then
  printf 'FAIL: without a mounted data folder the server goes on\n' >&2
  exit 1
fi
said=$(docker logs "$name" 2>&1)
case "$code $said" in
  "1 "*"the data folder is not mounted"*) ;;
  *)
    printf 'FAIL: without a mounted data folder it ends with %s and says\n%s\n' "$code" "$said" >&2
    exit 1
    ;;
esac
printf 'grelot image payload: a start without a mounted data folder was refused\n'
