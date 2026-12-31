#!/bin/sh
# What tests/image-smoke.conf cannot ask: a server whose data nobody has mounted ends at once and says why, or all of it
# would be gone at its next update. A named volume works for any user. The word of the older images is refused.
# Usage: tests/image-test.sh [IMAGE]
set -eu

image=${1:-ci-smoke:latest}
name=smoke-grelot-$$
trap 'docker rm -f -v "$name" >/dev/null 2>&1 || true; docker volume rm "$name" >/dev/null 2>&1 || true' EXIT

run() {
  docker run -d --name "$name" --read-only -e GRELOT_TOKEN=smoke-token-not-a-secret "$@" >/dev/null
}

# ends WHAT CODE WORDS: the container ends by itself with that code, and says that.
ends() {
  if ! code=$(timeout 60 docker wait "$name"); then
    printf 'FAIL: with %s the server goes on\n' "$1" >&2
    exit 1
  fi
  said=$(docker logs "$name" 2>&1)
  case "$code $said" in
    "$2 "*"$3"*) ;;
    *)
      printf 'FAIL: with %s it ends with %s and says\n%s\n' "$1" "$code" "$said" >&2
      exit 1
      ;;
  esac
  docker rm -f -v "$name" >/dev/null
}

run "$image"
ends 'no mount' 1 'the data folder is not mounted'
run --user 1000:1000 "$image"
ends 'no mount, as another user' 1 'the data folder is not mounted'
run -v /data "$image"
ends 'a volume without a name' 1 'the data folder is not mounted'
run "$image" serve
ends 'the word serve' 64 'grelotd starts without a word'

docker volume create "$name" >/dev/null
run --user 1000:1000 -v "$name:/data" "$image"
tries=0
until docker logs "$name" 2>&1 | grep -q '"msg":"server.started"'; do
  tries=$((tries + 1))
  if [ "$tries" -gt 60 ]; then
    printf 'FAIL: with a named volume the server does not start\n' >&2
    docker logs "$name" 2>&1 | tail -40 >&2
    exit 1
  fi
  sleep 1
done
printf 'grelot image payload: starts without a mounted data folder and with an old word were refused, and a named volume worked\n'
