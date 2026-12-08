#!/usr/bin/env bash
# Installs the release uploaded next to this script (xconn, router.yaml, compose.yaml) as the
# Deskconn Cloud Router, which Docker Compose runs from $home, and goes back to the previous
# release if the new one doesn't get ready.
set -euo pipefail

cd -- "$(dirname -- "$0")"
upload=$(pwd -P)
home=/opt/deskconn-cloud-router
project=deskconn-cloud-router
router_name=deskconn-xconn
# The container the router ran in before Compose, kept to go back to during the switch.
legacy_name=deskconn-xconn-previous
compose=(docker compose --project-directory "$home")
exec 9>/run/lock/deskconn-xconn-deploy.lock
flock -n 9

# The accounts database's directory (router.yaml's iam.store).
install -d -m 0700 /var/lib/deskconn-router

container_is_running() {
  test "$(docker inspect --format '{{.State.Running}}' "$1" 2>/dev/null)" = true
}

wait_ready() {
  local started_at=$1

  # Older XConn logs a bare "Ready"; 0.7.0 and later log
  # "<time>  INFO Router ready (config ...)".
  for ((attempt = 0; attempt < 40; attempt++)); do
    if ! container_is_running "$router_name"; then
      break
    fi
    if docker logs --since "$started_at" "$router_name" 2>&1 | grep -E '^Ready$| INFO Router ready( |$)' >/dev/null; then
      return 0
    fi
    sleep 1
  done
  docker logs --since "$started_at" "$router_name" >&2
  return 1
}

mkdir -p "$home/releases"
release=$home/releases/$(date -u +%Y%m%dT%H%M%SZ)
mkdir "$release"
cp xconn router.yaml "$release/"
cp compose.yaml "$home/compose.yaml.next"
# The upload is removed on exit, before a rollback runs Compose.
cd "$home"
previous_release=$(readlink "$home/current" || true)
legacy=false
switched=false
if docker container inspect "$router_name" >/dev/null 2>&1 &&
  [[ "$(docker inspect --format '{{index .Config.Labels "com.docker.compose.project"}}' "$router_name")" != "$project" ]]; then
  legacy=true
fi

restore_previous_router() {
  local deploy_status=$1
  trap - EXIT
  rm -rf "$upload" "$home/compose.yaml.next"
  if ((deploy_status == 0)); then
    return
  fi

  set +e
  rm -rf "$release"
  if ! $switched; then
    echo 'Deployment failed. The running router was left as it was.' >&2
    exit "$deploy_status"
  fi
  echo 'Deployment failed. Restoring the previous router.' >&2
  local started_at
  started_at=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  if $legacy; then
    "${compose[@]}" down
    rm -f "$home/compose.yaml" "$home/current"
    docker rename "$legacy_name" "$router_name"
    docker start "$router_name"
  elif [[ -n "$previous_release" ]]; then
    if [[ -f "$home/compose.yaml.previous" ]]; then
      mv "$home/compose.yaml.previous" "$home/compose.yaml"
    fi
    ln -sfn "$previous_release" "$home/current"
    "${compose[@]}" up -d --force-recreate
  fi
  if wait_ready "$started_at"; then
    echo 'Previous router is ready.' >&2
  else
    echo 'Previous router did not reach Ready.' >&2
  fi
  exit "$deploy_status"
}
trap 'restore_previous_router "$?"' EXIT
trap 'exit 1' HUP INT TERM

# Validate the release before stopping the running router.
image=$(docker compose --project-directory "$home" -f "$home/compose.yaml.next" config --images)
docker pull --quiet "$image"
docker run --rm --network none --volume "$release:/cloud-router:ro" --volume /etc/letsencrypt:/etc/letsencrypt:ro \
  --entrypoint /cloud-router/xconn "$image" router validate --config /cloud-router/router.yaml

if $legacy && docker container inspect "$legacy_name" >/dev/null 2>&1; then
  docker rm "$legacy_name"
fi
switched=true
if $legacy; then
  docker stop -t 3 "$router_name"
  docker rename "$router_name" "$legacy_name"
fi
if [[ -f "$home/compose.yaml" ]]; then
  cp -p "$home/compose.yaml" "$home/compose.yaml.previous"
fi
mv "$home/compose.yaml.next" "$home/compose.yaml"
ln -sfn "$release" "$home/current"
started_at=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
"${compose[@]}" up -d --force-recreate
wait_ready "$started_at"

# Keep the release before this one to go back to.
for old in "$home"/releases/*; do
  if [[ "$old" != "$release" && "$old" != "$previous_release" ]]; then
    rm -rf -- "$old"
  fi
done
if $legacy; then
  docker rm "$legacy_name"
  # The folders the router ran from before Compose.
  for old in /root/deskconn-cloud-router.*; do
    if [[ "$old" =~ ^/root/deskconn-cloud-router\.[a-zA-Z0-9]{8}$ && "$old" != "$upload" ]]; then
      rm -rf -- "$old"
    fi
  done
fi
echo 'Deskconn Cloud Router is ready.'
