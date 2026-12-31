#!/bin/sh
# What tests/image-smoke.conf cannot ask: a server whose data nobody has mounted ends at once and says why, or all of it
# would be gone at its next update, and what lies in a named volume or in a folder of the host outlives the container.
# The word of the older images is refused.
# Usage: tests/image-test.sh [IMAGE]
set -eu

image=${1:-ci-smoke:latest}
name=smoke-grelot-$$
host=
trusted=$(mktemp)
cleanup() {
  docker rm -f -v "$name" >/dev/null 2>&1 || true
  docker volume rm "$name" >/dev/null 2>&1 || true
  if [ -n "$host" ]; then rm -rf "$host"; fi
  rm -f "$trusted"
}
trap cleanup EXIT

run() {
  docker run -d --name "$name" --read-only "$@" >/dev/null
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

# healthy WHAT: the container gets well within its own health check.
healthy() {
  tries=0
  until [ "$(docker inspect --format '{{ .State.Health.Status }}' "$name")" = healthy ]; do
    tries=$((tries + 1))
    if [ "$tries" -gt 90 ]; then
      printf 'FAIL: with %s the server does not get well\n' "$1" >&2
      docker logs "$name" 2>&1 | tail -40 >&2
      exit 1
    fi
    sleep 1
  done
}

# calls PATH CURL_ARG...: one call that trusts the certificate that the server has made.
calls() {
  path=$1
  shift
  docker cp "$name:/data/tls-public/bundle.pem" - | tar -xO >"$trusted"
  curl -fsS --max-time 10 --cacert "$trusted" "$@" "https://$(docker port "$name" 29250/tcp)$path"
}

# asks PATH CURL_ARG...: one call of an agent.
asks() {
  path=$1
  shift
  calls "$path" -H "Authorization: Bearer $key" -H 'Grelot-Session: smoke:one' "$@"
}

# signs STEP JSON FIELD: one step of the first sign-in, as the server's own page makes it, and that field of its answer.
signs() {
  calls "/api/auth/$1" -H 'Sec-Fetch-Site: same-origin' -H 'Content-Type: application/json' -d "$2" | jq -er "$3"
}

# sets_up makes the first person with a second factor, and a key for one machine on the server itself.
sets_up() {
  token=$(docker exec "$name" /grelotd admin setup-token)
  ticket=$(signs setup/password "{\"username\":\"smoke@home.example\",\"password\":\"a sentinel of four words\",\"token\":\"$token\"}" .pending.ticket)
  secret=$(signs pending/totp/begin "{\"ticket\":\"$ticket\"}" .text)
  code=$(python3 -c '
import base64, hashlib, hmac, struct, sys, time
text = sys.argv[1].replace(" ", "").upper()
mac = hmac.digest(base64.b32decode(text + "=" * (-len(text) % 8)), struct.pack(">Q", int(time.time()) // 30), hashlib.sha1)
at = mac[-1] & 15
print("%06d" % ((struct.unpack(">I", mac[at:at + 4])[0] & 0x7FFFFFFF) % 1000000))' "$secret")
  signs pending/totp/finish "{\"ticket\":\"$ticket\",\"code\":\"$code\"}" .signed_in.recovery_code >/dev/null
  key=$(docker exec "$name" /grelotd admin create-key --label smoke --right use)
}

# stays WHAT DOCKER_ARG...: what an agent has said is there after the container was made anew.
stays() {
  what=$1
  shift
  run -p 127.0.0.1::29250 "$@" "$image"
  healthy "$what"
  sets_up
  asks /api/register -H 'Content-Type: application/json' -d '{"name":"smoke-agent","description":"it stays"}' >/dev/null
  docker rm -f -v "$name" >/dev/null
  run -p 127.0.0.1::29250 "$@" "$image"
  healthy "$what, a second time"
  case "$(asks /api/me)" in
    *smoke-agent*) ;;
    *)
      printf 'FAIL: with %s the data is gone with the container\n' "$what" >&2
      exit 1
      ;;
  esac
  docker rm -f -v "$name" >/dev/null
}

docker volume create "$name" >/dev/null
stays 'a named volume' --user 1000:1000 -v "$name:/data"
host=$(mktemp -d)
stays 'a folder of the host' --user "$(id -u):$(id -g)" -v "$host:/data"
printf 'grelot image payload: a start without a mounted data folder and one with an old word were refused, and the first person, a key and what an agent said with it stayed in a named volume and in a folder of the host\n'
