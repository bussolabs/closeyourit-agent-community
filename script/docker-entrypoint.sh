#!/bin/sh
# CYAG-30 — entrypoint of the container image: the agent never runs as root.
#
# The container starts as root for one short step, then drops it for good with su-exec:
#
# 1. the data folder is handed to the agent user. Volumes written by images before CYAG-30 belong
#    to root: without this step an automatic update (Watchtower and the like, which read no release
#    notes) would leave the agent unable to read its host credential, or would lose it. Only what is
#    not already the agent's is changed, so a normal restart touches nothing. The folder is written
#    by the agent, so nothing in it is trusted: a symbolic link is changed itself (chown -h), never
#    the file it points to, and the walk stays on the folder's own filesystem (-xdev). Otherwise an
#    agent taken over could plant a link to /etc/passwd or to this script and have root hand it
#    over at the next start;
# 2. the agent user joins the group owning the container engine socket, when one is mounted, so the
#    old examples that mount /var/run/docker.sock keep seeing the containers. Never group 0: that
#    would give the agent every file the root group can read, host folders mounted for the disk
#    metrics included. With the read-only proxy of examples/docker-compose.yml there is no socket
#    and nothing to grant.
#
# A container started with `--user` is already unprivileged: the agent starts as it is.
# `health` and `version` change nothing, they only run as the agent user.
set -eu

AGENT=/usr/local/bin/closeyourit-agent
AGENT_USER=closeyourit

fail() {
  printf 'docker-entrypoint: %s\n' "$*" >&2
  exit 1
}

# env_lookup KEY — the value the agent reads for KEY (utils.GetEnv): the first of CYI_AGENT_KEY,
# BESZEL_AGENT_KEY and KEY that is set wins, even when it is empty. Exit 1 when none is set.
env_lookup() {
  for name in "CYI_AGENT_$1" "BESZEL_AGENT_$1" "$1"; do
    if eval "[ -n \"\${$name+set}\" ]"; then
      eval "printf '%s' \"\$$name\""
      return 0
    fi
  done
  return 1
}

# Empty or unset, the agent uses its default folder (agent.GetDataDir).
data_dir="$(env_lookup DATA_DIR || true)"
[ -n "$data_dir" ] || data_dir=/var/lib/closeyourit-agent
# Set but empty, the agent does not monitor containers (newDockerManager): no socket to grant.
docker_host="$(env_lookup DOCKER_HOST || echo unix:///var/run/docker.sock)"

prepare_data_dir() {
  [ ! -L "$data_dir" ] || fail "the data folder $data_dir is a symbolic link: point CYI_AGENT_DATA_DIR at the real folder"
  mkdir -p "$data_dir" || fail "cannot create the data folder $data_dir"
  find "$data_dir" -xdev ! -user "$AGENT_USER" -exec chown -h "$AGENT_USER:$AGENT_USER" {} + \
    || fail "cannot hand $data_dir to $AGENT_USER (uid 10001): the agent would lose its host credential. Make the folder writable by root in the container (no read-only or root-squashed mount), or chown it to 10001:10001 on the host"
}

grant_socket() {
  case "$docker_host" in
    unix://*) socket="${docker_host#unix://}" ;;
    *) return 0 ;;
  esac
  [ -S "$socket" ] || return 0
  gid="$(stat -c %g "$socket")"
  if [ "$gid" = 0 ]; then
    printf 'docker-entrypoint: %s\n' "$socket belongs to group 0 (root): the agent is not added to the root group and will not see the containers. Use the read-only proxy of examples/docker-compose.yml, or give the socket a dedicated group on the host" >&2
    return 0
  fi
  group="$(awk -F: -v gid="$gid" '$3 == gid { print $1; exit }' /etc/group)"
  if [ -z "$group" ]; then
    group=container-engine
    addgroup -S -g "$gid" "$group" || fail "cannot create group $gid for $socket"
  fi
  if ! id -nG "$AGENT_USER" | tr ' ' '\n' | grep -qx "$group"; then
    addgroup "$AGENT_USER" "$group" || fail "cannot give $AGENT_USER access to $socket (group $group)"
  fi
}

if [ "$(id -u)" != 0 ]; then
  exec "$AGENT" "$@"
fi

case "${1:-}" in
  health | version | -v | --version) ;;
  *)
    prepare_data_dir
    grant_socket
    ;;
esac

exec su-exec "$AGENT_USER" "$AGENT" "$@"
